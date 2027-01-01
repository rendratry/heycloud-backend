package registrar

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rendratry/heycloud-backend/internal/domain"
)

const (
	rnaAPI = "https://api.rdash.id/v1"
	// rnaUnsure is how long an unanswered registration can still turn up.
	rnaUnsure = time.Hour
)

// The states of a domain at RNA.id. The others mean that it is in the account.
const (
	rnaPending         = 0
	rnaDeleted         = 4
	rnaPendingTransfer = 5
	rnaTransferredAway = 6
	rnaRejected        = 8
	rnaMoved           = 9
)

// RNA is the reseller API of RNA.id (RDASH), described at
// https://api.rdash.id/swagger. It answers only the IP addresses that were
// entered when the key was made.
type RNA struct {
	BaseURL    string
	resellerID string
	key        string
	client     *http.Client

	mu sync.Mutex
	// unsure has the names whose registration got no clear answer.
	unsure map[string]time.Time
}

func NewRNA(resellerID, key string) *RNA {
	return &RNA{BaseURL: rnaAPI, resellerID: resellerID, key: key, client: &http.Client{Timeout: 30 * time.Second}, unsure: map[string]time.Time{}}
}

func (r *RNA) Simulated() bool { return false }

// rnaError is a clear refusal. Every other error leaves the outcome open.
type rnaError struct {
	status  int
	message string
}

func (e *rnaError) Error() string { return fmt.Sprintf("rna.id: %d: %s", e.status, e.message) }

// flexible accepts the numbers, strings and booleans that the API mixes.
type flexible string

func (f *flexible) UnmarshalJSON(raw []byte) error {
	*f = flexible(strings.Trim(string(raw), `"`))
	if *f == "null" {
		*f = ""
	}
	return nil
}

func (f flexible) number() int {
	n, _ := strconv.Atoi(string(f))
	return n
}

func (f flexible) yes() bool { return f == "1" || f == "true" }

// Balance returns the deposit, such as "IDR 300000.00".
func (r *RNA) Balance(ctx context.Context) (string, error) {
	var out struct {
		Currency string   `json:"currency"`
		Balance  flexible `json:"balance"`
	}
	err := r.call(ctx, http.MethodGet, "/account/balance", nil, &out, nil)
	return out.Currency + " " + string(out.Balance), err
}

// Available is false for premium names too, which cost far more than our price.
func (r *RNA) Available(ctx context.Context, name string) (bool, error) {
	type answer struct {
		Name      string   `json:"name"`
		Available flexible `json:"available"`
		Premium   flexible `json:"is_premium_name"`
		Limited   flexible `json:"is_limited_char"`
	}
	var raw json.RawMessage
	if err := r.call(ctx, http.MethodGet, "/domains/availability", url.Values{"domain": {name}}, &raw, nil); err != nil {
		return false, err
	}
	// The documentation describes a list, and its example is a single object.
	answers := []answer{{}}
	if json.Unmarshal(raw, &answers[0]) != nil {
		if err := json.Unmarshal(raw, &answers); err != nil {
			return false, fmt.Errorf("rna.id: unexpected availability: %w", err)
		}
	}
	for _, a := range answers {
		if strings.EqualFold(a.Name, name) {
			return a.Available.yes() && !a.Premium.yes() && !a.Limited.yes(), nil
		}
	}
	return false, errors.New("rna.id: the availability of " + name + " is missing in the answer")
}

func (r *RNA) Find(ctx context.Context, name string) (Registration, error) {
	type item struct {
		ID        flexible `json:"id"`
		Name      string   `json:"name"`
		Status    flexible `json:"status"`
		Label     string   `json:"status_label"`
		Reason    string   `json:"status_reason"`
		ExpiresAt string   `json:"expired_at"`
		NS1       string   `json:"nameserver_1"`
		NS2       string   `json:"nameserver_2"`
		NS3       string   `json:"nameserver_3"`
		NS4       string   `json:"nameserver_4"`
		NS5       string   `json:"nameserver_5"`
	}
	found, err := list[item](ctx, r, "/domains", url.Values{"name": {name}})
	if err != nil {
		return Registration{}, err
	}
	var problem error
	for _, d := range found {
		if !strings.EqualFold(d.Name, name) {
			continue
		}
		switch d.Status.number() {
		case rnaDeleted, rnaTransferredAway, rnaMoved:
			continue
		case rnaPending, rnaPendingTransfer, rnaRejected:
			// Registering it again could pay twice, so staff has a look.
			problem = fmt.Errorf("rna.id: the domain is %q in the account %s", d.Label, d.Reason)
			continue
		}
		expires, err := time.Parse(time.DateOnly, d.ExpiresAt[:min(len(d.ExpiresAt), len(time.DateOnly))])
		if err != nil {
			return Registration{}, fmt.Errorf("rna.id: no end date for %s: %w", name, err)
		}
		r := Registration{Reference: string(d.ID), ExpiresAt: expires}
		for _, ns := range []string{d.NS1, d.NS2, d.NS3, d.NS4, d.NS5} {
			if ns != "" {
				r.Nameservers = append(r.Nameservers, strings.TrimSuffix(strings.ToLower(ns), "."))
			}
		}
		return r, nil
	}
	if problem != nil {
		return Registration{}, problem
	}
	return Registration{}, ErrNotOurs
}

func (r *RNA) Register(ctx context.Context, name string, owner domain.Registrant) error {
	free, err := r.Available(ctx, name)
	if err != nil {
		return err
	}
	if !free {
		if r.isUnsure(name) {
			return errors.New("rna.id: an earlier registration got no answer, and the name is taken now: look it up in the RNA.id account")
		}
		return ErrTaken
	}
	customer, contact, err := r.customer(ctx, owner)
	if err != nil {
		return err
	}
	form := url.Values{"name": {name}, "period": {"1"}, "customer_id": {customer}}
	if contact != "" {
		form.Set("registrant_contact_id", contact)
	}
	err = r.call(ctx, http.MethodPost, "/domains", form, nil, nil)
	if refused := (*rnaError)(nil); err != nil && !errors.As(err, &refused) {
		r.mu.Lock()
		r.unsure[name] = time.Now()
		r.mu.Unlock()
	}
	return err
}

func (r *RNA) isUnsure(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return time.Since(r.unsure[name]) < rnaUnsure
}

// person is a customer or a contact.
type person struct {
	ID           flexible `json:"id"`
	Name         string   `json:"name"`
	Email        string   `json:"email"`
	Organization string   `json:"organization"`
	Street       string   `json:"street_1"`
	City         string   `json:"city"`
	State        string   `json:"state"`
	PostalCode   string   `json:"postal_code"`
	Voice        string   `json:"voice"`
}

func (p person) is(o domain.Registrant) bool {
	return p.Name == o.Name && strings.EqualFold(p.Email, o.Email) && p.Organization == organization(o) && p.Street == o.Address &&
		p.City == o.City && p.State == o.Province && p.PostalCode == o.PostalCode && p.Voice == o.Phone
}

// The API requires an organization, also for private persons.
func organization(o domain.Registrant) string { return cmp.Or(o.Organization, o.Name) }

// customer returns the customer with the owner's email, and the contact with
// the other details when those of the customer differ.
func (r *RNA) customer(ctx context.Context, o domain.Registrant) (id, contact string, err error) {
	form := url.Values{"name": {o.Name}, "email": {o.Email}, "organization": {organization(o)}, "street_1": {o.Address}, "city": {o.City},
		"state": {o.Province}, "country_code": {"ID"}, "postal_code": {o.PostalCode}, "voice": {o.Phone}}
	byEmail := url.Values{"email": {o.Email}}
	customers, err := list[person](ctx, r, "/customers", byEmail)
	if err != nil {
		return "", "", err
	}
	for _, c := range customers {
		if !strings.EqualFold(c.Email, o.Email) {
			continue
		}
		if c.is(o) {
			return string(c.ID), "", nil
		}
		path := "/customers/" + string(c.ID) + "/contacts"
		contacts, err := list[person](ctx, r, path, byEmail)
		if err != nil {
			return "", "", err
		}
		for _, have := range contacts {
			if have.is(o) {
				return string(c.ID), string(have.ID), nil
			}
		}
		form.Set("label", "Registrant")
		var created person
		err = r.call(ctx, http.MethodPost, path, form, &created, nil)
		return string(c.ID), string(created.ID), err
	}
	// Clients manage domains here, so nobody needs this password.
	password := "Hc1!" + rand.Text()
	form.Set("password", password)
	form.Set("password_confirmation", password)
	var created person
	err = r.call(ctx, http.MethodPost, "/customers", form, &created, nil)
	if err == nil && created.ID == "" {
		err = errors.New("rna.id: the new customer has no id")
	}
	return string(created.ID), "", err
}

func (r *RNA) Renew(ctx context.Context, _ string, current Registration) error {
	return r.call(ctx, http.MethodPost, "/domains/"+current.Reference+"/renew",
		url.Values{"period": {"1"}, "current_date": {current.ExpiresAt.Format(time.DateOnly)}}, nil, nil)
}

func (r *RNA) Records(ctx context.Context, name string, current Registration) (domain.Zone, error) {
	var records []struct {
		Name    string   `json:"name"`
		Type    string   `json:"type"`
		Content string   `json:"content"`
		TTL     flexible `json:"ttl"`
	}
	if err := r.call(ctx, http.MethodGet, "/domains/"+current.Reference+"/dns", nil, &records, nil); err != nil {
		return nil, err
	}
	zone := domain.Zone{}
	for _, have := range records {
		host := strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(have.Name), "."), name)
		record := domain.DNSRecord{Host: cmp.Or(strings.TrimSuffix(host, "."), "@"), Type: strings.ToUpper(have.Type), Value: have.Content, TTL: cmp.Or(have.TTL.number(), domain.DNSTTL)}
		switch record.Type {
		case "NS", "SOA":
			continue
		case "MX":
			if priority, target, ok := strings.Cut(strings.TrimSpace(record.Value), " "); ok {
				record.Priority, record.Value = flexible(priority).number(), strings.TrimSpace(target)
			}
			record.Value = strings.TrimSuffix(record.Value, ".")
		case "CNAME":
			record.Value = strings.TrimSuffix(record.Value, ".")
		case "TXT", "SPF":
			record.Value = domain.UnquoteTXT(record.Value)
		}
		zone = append(zone, record)
	}
	return zone, nil
}

// SaveRecords sends the whole zone, because the API documents that as replacing
// every record. It does not say whether the endpoint for one record keeps
// others with the same name and type, such as two TXT records.
func (r *RNA) SaveRecords(ctx context.Context, _ string, current Registration, zone domain.Zone) error {
	path := "/domains/" + current.Reference + "/dns"
	if len(zone) == 0 {
		return r.call(ctx, http.MethodDelete, path, nil, nil, nil)
	}
	form := url.Values{}
	for i, record := range zone {
		content := record.Value
		switch record.Type {
		case "MX":
			content = strconv.Itoa(record.Priority) + " " + content + "."
		case "CNAME":
			content += "."
		}
		at := fmt.Sprintf("records[%d]", i)
		form.Set(at+"[name]", record.Host)
		form.Set(at+"[type]", record.Type)
		form.Set(at+"[content]", content)
		form.Set(at+"[ttl]", strconv.Itoa(record.TTL))
	}
	return refusal(r.call(ctx, http.MethodPost, path, form, nil, nil))
}

// SetNameservers takes at most four, because the documentation is unclear about
// the name of the fifth field.
func (r *RNA) SetNameservers(ctx context.Context, _ string, current Registration, nameservers []string) error {
	form := url.Values{}
	for i, ns := range nameservers[:min(len(nameservers), 4)] {
		form.Set(fmt.Sprintf("nameserver[%d]", i), ns)
	}
	return refusal(r.call(ctx, http.MethodPut, "/domains/"+current.Reference+"/ns", form, nil, nil))
}

// refusal marks an answer about what the client entered.
func refusal(err error) error {
	if refused := (*rnaError)(nil); errors.As(err, &refused) && (refused.status == http.StatusUnprocessableEntity || refused.status == http.StatusBadRequest) {
		return fmt.Errorf("%w: %w", ErrRefused, err)
	}
	return err
}

type pageInfo struct {
	LastPage flexible `json:"last_page"`
}

// list reads every page, because the filters of the API also match parts.
func list[T any](ctx context.Context, r *RNA, path string, query url.Values) (out []T, err error) {
	query.Set("limit", "100")
	for page := 1; ; page++ {
		query.Set("page", strconv.Itoa(page))
		var batch []T
		var meta pageInfo
		if err := r.call(ctx, http.MethodGet, path, query, &batch, &meta); err != nil {
			return nil, err
		}
		out = append(out, batch...)
		if len(batch) == 0 || page >= meta.LastPage.number() {
			return out, nil
		}
	}
}

// call sends values in the query of a GET, and as a form otherwise.
func (r *RNA) call(ctx context.Context, method, path string, values url.Values, data any, meta *pageInfo) error {
	target, body := r.BaseURL+path, io.Reader(nil)
	if method == http.MethodGet {
		target += "?" + values.Encode()
	} else {
		body = strings.NewReader(values.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return err
	}
	req.SetBasicAuth(r.resellerID, r.key)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := r.client.Do(req)
	if err != nil {
		return fmt.Errorf("rna.id: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("rna.id: %w", err)
	}
	var reply struct {
		Success *bool               `json:"success"`
		Message string              `json:"message"`
		Errors  map[string][]string `json:"errors"`
		Data    json.RawMessage     `json:"data"`
		Meta    pageInfo            `json:"meta"`
	}
	parsed := json.Unmarshal(raw, &reply)
	if res.StatusCode >= 400 && res.StatusCode < 500 || parsed == nil && reply.Success != nil && !*reply.Success {
		message := cmp.Or(reply.Message, http.StatusText(res.StatusCode))
		for field, problems := range reply.Errors {
			message += " (" + field + ": " + strings.Join(problems, ", ") + ")"
		}
		if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
			message += " Check RNA_RESELLER_ID, RNA_API_KEY and the IP addresses allowed for the key."
		}
		return &rnaError{res.StatusCode, message}
	}
	if res.StatusCode >= 300 || parsed != nil {
		return fmt.Errorf("rna.id: unexpected answer with status %d", res.StatusCode)
	}
	if meta != nil {
		*meta = reply.Meta
	}
	if data == nil {
		return nil
	}
	if err := json.Unmarshal(reply.Data, data); err != nil {
		return fmt.Errorf("rna.id: unexpected data: %w", err)
	}
	return nil
}
