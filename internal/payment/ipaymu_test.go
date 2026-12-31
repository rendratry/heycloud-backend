package payment

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSignMatchesIndependentImplementation(t *testing.T) {
	// Expected value computed with Python's hmac and hashlib.
	want := "7dd3a88fd4110f916ecf4cb90f9427ae0195ebf0bcb942b2a2ae6f960c2e5ff8"
	if got := Sign("117900", "key-1", []byte(`{"transactionId":"4719"}`)); got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func fakeIPaymu(t *testing.T, path, response string, check func(map[string]any)) *IPaymuProvider {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path != path || r.Header.Get("va") != "117900" || len(r.Header.Get("timestamp")) != 14 {
			t.Errorf("unexpected request %s %v", r.URL.Path, r.Header)
		}
		if r.Header.Get("signature") != Sign("117900", "key-1", body) {
			t.Error("the signature does not cover the sent body")
		}
		var in map[string]any
		if err := json.Unmarshal(body, &in); err != nil {
			t.Error(err)
		}
		if check != nil {
			check(in)
		}
		io.WriteString(w, response) //nolint:errcheck
	}))
	t.Cleanup(srv.Close)
	p := NewIPaymu("sandbox", "117900", "key-1", "https://api.example.com/hook")
	p.baseURL = srv.URL
	return p
}

func TestCreateCheckout(t *testing.T) {
	p := fakeIPaymu(t, "/payment", `{"Status":200,"Message":"success","Data":{"SessionID":"S1","Url":"https://sandbox.ipaymu.com/payment/S1"}}`,
		func(in map[string]any) {
			if in["referenceId"] != "HC-2026-0001" || in["price"].([]any)[0] != "49000" || in["notifyUrl"] != "https://api.example.com/hook" {
				t.Errorf("unexpected body %v", in)
			}
		})
	s, err := p.CreateCheckout(t.Context(), CheckoutRequest{InvoiceNumber: "HC-2026-0001", AmountIDR: 49000, ExpiresHours: 24})
	if err != nil || s.Reference != "S1" || s.URL != "https://sandbox.ipaymu.com/payment/S1" {
		t.Fatalf("got %+v, %v", s, err)
	}
	p = fakeIPaymu(t, "/payment", `{"Status":401,"Message":"unauthorized","Data":null}`, nil)
	if _, err := p.CreateCheckout(t.Context(), CheckoutRequest{}); err == nil {
		t.Fatal("a rejected request must fail")
	}
}

func TestTransactionStates(t *testing.T) {
	for status, want := range map[string]State{`1`: StatePaid, `"6"`: StatePaid, `0`: StatePending, `7`: StatePending, `-2`: StateClosed, `3`: StateClosed, `5`: StateClosed} {
		p := fakeIPaymu(t, "/transaction", `{"Status":200,"Data":{"TransactionId":4719,"ReferenceId":"HC-2026-0001","Amount":"49000.00","Status":`+status+`}}`, nil)
		got, err := p.Transaction(t.Context(), "4719")
		if err != nil || got.State != want || got.AmountIDR != 49000 || got.InvoiceNumber != "HC-2026-0001" || got.ID != "4719" {
			t.Errorf("status %s: got %+v, %v", status, got, err)
		}
	}
}
