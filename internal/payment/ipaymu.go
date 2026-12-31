package payment

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	sandboxURL    = "https://sandbox.ipaymu.com/api/v2"
	productionURL = "https://my.ipaymu.com/api/v2"
)

// iPaymu expects its timestamp header in Indonesian local time.
var wib = time.FixedZone("WIB", 7*3600)

// IPaymuProvider implements iPaymu API v2 redirect payments.
// Reference: https://docs.ipaymu.com/en/docs/payment/redirect-payment
type IPaymuProvider struct {
	baseURL     string
	va          string
	apiKey      string
	callbackURL string
	client      *http.Client
}

func NewIPaymu(env, va, apiKey, callbackURL string) *IPaymuProvider {
	base := sandboxURL
	if env == "production" {
		base = productionURL
	}
	return &IPaymuProvider{baseURL: base, va: va, apiKey: apiKey, callbackURL: callbackURL, client: &http.Client{Timeout: 20 * time.Second}}
}

func (*IPaymuProvider) Name() string { return "ipaymu" }

// Sign computes HMAC-SHA256("POST:{VA}:{sha256(body)}:{API_KEY}") keyed with
// the API key. The body must be the exact bytes that are sent.
func Sign(va, apiKey string, body []byte) string {
	sum := sha256.Sum256(body)
	mac := hmac.New(sha256.New, []byte(apiKey))
	fmt.Fprintf(mac, "POST:%s:%s:%s", va, hex.EncodeToString(sum[:]), apiKey)
	return hex.EncodeToString(mac.Sum(nil))
}

func (p *IPaymuProvider) CreateCheckout(ctx context.Context, req CheckoutRequest) (Session, error) {
	body := map[string]any{
		"product":     []string{req.Description},
		"qty":         []string{"1"},
		"price":       []string{strconv.FormatInt(req.AmountIDR, 10)},
		"description": []string{req.InvoiceNumber},
		"returnUrl":   req.ReturnURL,
		"cancelUrl":   req.CancelURL,
		"notifyUrl":   p.callbackURL,
		"referenceId": req.InvoiceNumber,
		"buyerName":   req.BuyerName,
		"buyerEmail":  req.BuyerEmail,
		"expired":     req.ExpiresHours,
		// The merchant absorbs the fee, so the paid amount equals the invoice.
		"feeDirection": "MERCHANT",
	}
	if req.BuyerPhone != "" {
		body["buyerPhone"] = req.BuyerPhone
	}
	var data struct {
		SessionID string `json:"SessionID"`
		URL       string `json:"Url"`
	}
	if err := p.post(ctx, "/payment", body, &data); err != nil {
		return Session{}, err
	}
	if u, err := url.Parse(data.URL); err != nil || u.Scheme != "https" || data.SessionID == "" {
		return Session{}, errors.New("ipaymu: response has no usable payment session")
	}
	return Session{Reference: data.SessionID, URL: data.URL}, nil
}

func (p *IPaymuProvider) Transaction(ctx context.Context, id string) (Transaction, error) {
	var data struct {
		TransactionID flexible `json:"TransactionId"`
		ReferenceID   flexible `json:"ReferenceId"`
		Amount        flexible `json:"Amount"`
		Status        flexible `json:"Status"`
	}
	if err := p.post(ctx, "/transaction", map[string]any{"transactionId": id}, &data); err != nil {
		return Transaction{}, err
	}
	amount, err := strconv.ParseFloat(string(data.Amount), 64)
	if err != nil {
		return Transaction{}, fmt.Errorf("ipaymu: unreadable amount %q", data.Amount)
	}
	t := Transaction{ID: string(data.TransactionID), InvoiceNumber: string(data.ReferenceID), AmountIDR: int64(math.Floor(amount)), State: StateClosed}
	switch string(data.Status) {
	case "1", "6": // success, success but not yet settled to the merchant
		t.State = StatePaid
	case "0", "7": // pending, held in escrow
		t.State = StatePending
	}
	return t, nil
}

func (p *IPaymuProvider) post(ctx context.Context, path string, payload, data any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("va", p.va)
	req.Header.Set("signature", Sign(p.va, p.apiKey, body))
	req.Header.Set("timestamp", time.Now().In(wib).Format("20060102150405"))

	res, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("ipaymu: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("ipaymu: %w", err)
	}
	var envelope struct {
		Status  int             `json:"Status"`
		Message string          `json:"Message"`
		Data    json.RawMessage `json:"Data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return fmt.Errorf("ipaymu: HTTP %d with an unreadable body", res.StatusCode)
	}
	if res.StatusCode == http.StatusNotFound || envelope.Status == http.StatusNotFound {
		return ErrUnknownTransaction
	}
	if res.StatusCode != http.StatusOK || envelope.Status != http.StatusOK {
		return fmt.Errorf("ipaymu: HTTP %d, status %d: %s", res.StatusCode, envelope.Status, envelope.Message)
	}
	return json.Unmarshal(envelope.Data, data)
}

// flexible reads a JSON string, number or null, since iPaymu mixes them.
type flexible string

func (f *flexible) UnmarshalJSON(b []byte) error {
	if s := string(b); s != "null" {
		*f = flexible(strings.Trim(s, `"`))
	}
	return nil
}
