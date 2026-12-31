// Package dns keeps the records of client subdomains in Cloudflare.
package dns

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	cloudflareAPI = "https://api.cloudflare.com/client/v4"
	perPage       = 1000
	// ttl is short, so visitors follow a site quickly to another node.
	ttl = 60
)

// ErrOccupied means somebody else's record uses the name. It is never changed.
var ErrOccupied = errors.New("a DNS record that Hey Cloud did not create already uses this name, remove it in Cloudflare first")

// Record is one entry in the zone.
type Record struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	Comment string `json:"comment"`
}

func (r Record) isAddress() bool { return r.Type == "A" || r.Type == "AAAA" || r.Type == "CNAME" }

// Cloudflare manages one zone. The records it creates carry a comment that
// names the environment and the deployment, and it only changes those.
type Cloudflare struct {
	BaseURL string
	token   string
	zoneID  string
	owner   string
	client  *http.Client
}

func NewCloudflare(token, zoneID, environment string) *Cloudflare {
	return &Cloudflare{BaseURL: cloudflareAPI, token: token, zoneID: zoneID, owner: "heycloud:" + environment + ":",
		client: &http.Client{Timeout: 15 * time.Second}}
}

func (c *Cloudflare) comment(deploymentID int64) string {
	return c.owner + strconv.FormatInt(deploymentID, 10) + " (automatic, do not edit)"
}

// Deployment returns the deployment that a managed record belongs to.
func (c *Cloudflare) Deployment(r Record) (id int64, managed bool) {
	rest, ok := strings.CutPrefix(r.Comment, c.owner)
	if !ok {
		return 0, false
	}
	number, _, _ := strings.Cut(rest, " ")
	id, err := strconv.ParseInt(number, 10, 64)
	return id, err == nil
}

// Matches tells whether r already sends the deployment's visitors to ip.
func (c *Cloudflare) Matches(r Record, deploymentID int64, ip string) bool {
	id, managed := c.Deployment(r)
	return managed && id == deploymentID && r.Type == recordType(ip) && sameIP(r.Content, ip)
}

// Point makes host resolve to ip and reports whether anything changed. A
// record made by hand is adopted when it already has the right address.
func (c *Cloudflare) Point(ctx context.Context, deploymentID int64, host, ip string) (changed bool, err error) {
	records, err := c.list(ctx, url.Values{"name.exact": {host}})
	if err != nil {
		return false, err
	}
	want := recordType(ip)
	var keep *Record
	var extra []Record
	for _, r := range records {
		_, managed := c.Deployment(r)
		switch {
		case !r.isAddress() || !strings.EqualFold(r.Name, host):
		case !managed && (r.Type != want || !sameIP(r.Content, ip)):
			return false, ErrOccupied
		case r.Type == want && keep == nil:
			keep = &r
		case managed:
			extra = append(extra, r)
		}
	}
	switch {
	case keep == nil:
		// Not proxied: Caddy on the node obtains the certificate itself.
		var created Record
		err = c.call(ctx, http.MethodPost, "", map[string]any{"type": want, "name": host, "content": ip, "ttl": ttl, "proxied": false,
			"comment": c.comment(deploymentID)}, &created)
		if err == nil && !strings.EqualFold(created.Name, host) {
			err = errors.Join(fmt.Errorf("cloudflare created %q instead of %q: CLOUDFLARE_ZONE_ID is not the zone of this domain", created.Name, host),
				c.Delete(ctx, created.ID))
		}
		changed = true
	case !c.Matches(*keep, deploymentID, ip):
		// The proxy setting is left alone, so an admin can turn it on.
		err = c.call(ctx, http.MethodPatch, "/"+keep.ID, map[string]any{"content": ip, "comment": c.comment(deploymentID)}, nil)
		changed = true
	}
	for _, r := range extra {
		if err != nil {
			break
		}
		err, changed = c.Delete(ctx, r.ID), true
	}
	return changed && err == nil, err
}

func (c *Cloudflare) Delete(ctx context.Context, recordID string) error {
	return c.call(ctx, http.MethodDelete, "/"+recordID, nil, nil)
}

// Records lists the whole zone.
func (c *Cloudflare) Records(ctx context.Context) ([]Record, error) {
	return c.list(ctx, url.Values{})
}

func (c *Cloudflare) list(ctx context.Context, query url.Values) (out []Record, err error) {
	query.Set("per_page", strconv.Itoa(perPage))
	for page := 1; ; page++ {
		query.Set("page", strconv.Itoa(page))
		var batch []Record
		if err := c.call(ctx, http.MethodGet, "?"+query.Encode(), nil, &batch); err != nil {
			return nil, err
		}
		out = append(out, batch...)
		if len(batch) < perPage {
			return out, nil
		}
	}
}

func (c *Cloudflare) call(ctx context.Context, method, path string, body, result any) error {
	var payload io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+"/zones/"+c.zoneID+"/dns_records"+path, payload)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("cloudflare is unreachable: %w", err)
	}
	defer res.Body.Close()
	var reply struct {
		Success bool `json:"success"`
		Errors  []struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 32<<20)).Decode(&reply); err != nil {
		return fmt.Errorf("cloudflare replied HTTP %d without readable JSON", res.StatusCode)
	}
	if res.StatusCode >= 300 || !reply.Success {
		reasons := make([]string, len(reply.Errors))
		for i, e := range reply.Errors {
			reasons[i] = fmt.Sprintf("%s (code %d)", e.Message, e.Code)
		}
		return fmt.Errorf("cloudflare refused the request with HTTP %d: %s", res.StatusCode, strings.Join(reasons, "; "))
	}
	if result == nil {
		return nil
	}
	return json.Unmarshal(reply.Result, result)
}

func recordType(ip string) string {
	if a, err := netip.ParseAddr(ip); err == nil && a.Is6() && !a.Is4In6() {
		return "AAAA"
	}
	return "A"
}

func sameIP(a, b string) bool {
	x, errX := netip.ParseAddr(a)
	y, errY := netip.ParseAddr(b)
	return errX == nil && errY == nil && x == y
}
