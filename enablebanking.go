package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// enableBanking reads transactions through Enable Banking (https://enablebanking.com/docs/api/reference/),
// the EU open banking service we use for Santander Portugal. The app runs in its free
// "restricted" mode, which only reads accounts linked in its Control Panel.
type enableBanking struct {
	appID       string
	key         *rsa.PrivateKey
	bank        string // the bank's name in Enable Banking
	country     string
	redirectURL string
	db          *store
	client      *http.Client
	baseURL     string
	now         func() time.Time
}

const (
	ebBaseURL  = "https://api.enablebanking.com"
	ebSession  = "enablebanking_session" // settings key
	ebSource   = "enablebanking"
	ebAccounts = "Santander"
	// The longest consent Santander Totta gives, less a day so the bank never refuses it.
	ebConsentLength = 179 * 24 * time.Hour
)

// ebLink is a consent the user gave at the bank. It is saved, so imports keep working
// after restarts, until it expires.
type ebLink struct {
	SessionID  string      `json:"session_id"`
	ValidUntil time.Time   `json:"valid_until"`
	Accounts   []ebAccount `json:"accounts"`
}

type ebAccount struct {
	UID      string `json:"uid"`      // changes with each consent
	Hash     string `json:"hash"`     // stays the same, so it is part of transaction IDs
	Name     string `json:"name"`     // for showing
	Currency string `json:"currency"` // the account's own currency
}

func newEnableBanking(appID, keyPEM, redirectURL string, db *store) (*enableBanking, error) {
	block, _ := pem.Decode([]byte(keyPEM))
	if block == nil {
		return nil, errors.New("Enable Banking key is not a PEM file")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		if parsed, err = x509.ParsePKCS1PrivateKey(block.Bytes); err != nil {
			return nil, fmt.Errorf("read Enable Banking key: %w", err)
		}
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("Enable Banking key is not an RSA key")
	}
	return &enableBanking{
		appID: strings.TrimSpace(appID), key: key, bank: "Santander Totta", country: "PT",
		redirectURL: redirectURL, db: db, client: &http.Client{Timeout: 2 * time.Minute},
		baseURL: ebBaseURL, now: time.Now,
	}, nil
}

// token is a short-lived JWT signed with our key, which Enable Banking checks on each request.
func (e *enableBanking) token() (string, error) {
	enc := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	now := e.now().Unix()
	head := enc(map[string]string{"typ": "JWT", "alg": "RS256", "kid": e.appID})
	body := enc(map[string]any{"iss": "enablebanking.com", "aud": "api.enablebanking.com", "iat": now, "exp": now + 3600})
	sum := sha256.Sum256([]byte(head + "." + body))
	sig, err := rsa.SignPKCS1v15(nil, e.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return head + "." + body + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// call sends a request and decodes the JSON reply into out.
func (e *enableBanking) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, e.baseURL+path, body)
	if err != nil {
		return err
	}
	tok, err := e.token()
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1000))
		return fmt.Errorf("Enable Banking %s %s answered %s: %s", method, strings.SplitN(path, "?", 2)[0], resp.Status, bytes.TrimSpace(msg))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// startAuth returns the bank's page where the user gives consent. The bank then sends
// them to redirectURL with a code, and state, which must match.
func (e *enableBanking) startAuth(ctx context.Context, state string) (string, error) {
	req := map[string]any{
		"access":       map[string]any{"valid_until": e.now().Add(ebConsentLength).UTC().Format(time.RFC3339)},
		"aspsp":        map[string]string{"name": e.bank, "country": e.country},
		"state":        state,
		"redirect_url": e.redirectURL,
		"psu_type":     "personal",
	}
	var resp struct {
		URL string `json:"url"`
	}
	if err := e.call(ctx, "POST", "/auth", req, &resp); err != nil {
		return "", err
	}
	return resp.URL, nil
}

// finishAuth turns the code from the bank's redirect into a saved link.
func (e *enableBanking) finishAuth(ctx context.Context, code string) (ebLink, error) {
	var resp struct {
		SessionID string `json:"session_id"`
		Access    struct {
			ValidUntil time.Time `json:"valid_until"`
		} `json:"access"`
		Accounts []struct {
			UID       string `json:"uid"`
			Hash      string `json:"identification_hash"`
			Name      string `json:"name"`
			Currency  string `json:"currency"`
			AccountID struct {
				IBAN string `json:"iban"`
			} `json:"account_id"`
		} `json:"accounts"`
	}
	if err := e.call(ctx, "POST", "/sessions", map[string]string{"code": code}, &resp); err != nil {
		return ebLink{}, err
	}
	link := ebLink{SessionID: resp.SessionID, ValidUntil: resp.Access.ValidUntil}
	for _, a := range resp.Accounts {
		name := a.Name
		if iban := a.AccountID.IBAN; len(iban) > 4 {
			name = strings.TrimSpace(name + " …" + iban[len(iban)-4:])
		}
		link.Accounts = append(link.Accounts, ebAccount{UID: a.UID, Hash: a.Hash, Name: name, Currency: a.Currency})
	}
	if len(link.Accounts) == 0 {
		return ebLink{}, errors.New("the bank shared no accounts. In restricted mode, only accounts linked in Enable Banking's Control Panel can be read")
	}
	return link, e.db.setJSON(ebSession, link)
}

// link returns the saved consent, if there is one.
func (e *enableBanking) link() (ebLink, bool, error) {
	var l ebLink
	ok, err := e.db.getJSON(ebSession, &l)
	return l, ok, err
}

type ebTransaction struct {
	EntryReference string `json:"entry_reference"`
	Amount         struct {
		Amount   string `json:"amount"`
		Currency string `json:"currency"`
	} `json:"transaction_amount"`
	Indicator   string   `json:"credit_debit_indicator"` // CRDT is money in, DBIT money out
	Status      string   `json:"status"`
	BookingDate string   `json:"booking_date"`
	ValueDate   string   `json:"value_date"`
	Remittance  []string `json:"remittance_information"`
	Creditor    *ebParty `json:"creditor"`
	Debtor      *ebParty `json:"debtor"`
}

type ebParty struct {
	Name string `json:"name"`
}

func (e *enableBanking) fetch(ctx context.Context, start time.Time) ([]transaction, []string, error) {
	l, ok, err := e.link()
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		return nil, nil, errNotConnected
	}
	if e.now().After(l.ValidUntil) {
		return nil, nil, errors.New("the Santander consent has expired: connect Santander again")
	}
	var txns []transaction
	for _, a := range l.Accounts {
		q := url.Values{"date_from": {start.UTC().Format(time.DateOnly)}, "transaction_status": {"BOOK"}}
		seen := map[string]int{}
		for {
			var page struct {
				Transactions    []ebTransaction `json:"transactions"`
				ContinuationKey string          `json:"continuation_key"`
			}
			if err := e.call(ctx, "GET", "/accounts/"+url.PathEscape(a.UID)+"/transactions?"+q.Encode(), nil, &page); err != nil {
				return nil, nil, err
			}
			for _, t := range page.Transactions {
				tx, err := t.toTransaction(a, seen)
				if err != nil {
					return nil, nil, err
				}
				txns = append(txns, tx)
			}
			if page.ContinuationKey == "" {
				break
			}
			q.Set("continuation_key", page.ContinuationKey)
		}
	}
	var warnings []string
	if left := l.ValidUntil.Sub(e.now()); left < 14*24*time.Hour {
		warnings = append(warnings, fmt.Sprintf("The Santander consent ends on %s: connect Santander again before then.", l.ValidUntil.Format(time.DateOnly)))
	}
	return txns, warnings, nil
}

// toTransaction converts t. seen counts transactions that look identical, so two equal
// payments on one day stay two when the bank gives them no reference.
func (t ebTransaction) toTransaction(a ebAccount, seen map[string]int) (transaction, error) {
	minor, err := parseMinor(strings.TrimPrefix(t.Amount.Amount, "-"))
	if err != nil {
		return transaction{}, err
	}
	payee := ""
	if t.Indicator == "DBIT" {
		minor = -minor
		if t.Creditor != nil {
			payee = t.Creditor.Name
		}
	} else if t.Debtor != nil {
		payee = t.Debtor.Name
	}
	date := t.BookingDate
	if date == "" {
		date = t.ValueDate
	}
	day, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return transaction{}, fmt.Errorf("transaction date %q: %w", date, err)
	}
	desc := strings.Join(strings.Fields(strings.Join(t.Remittance, " ")), " ")

	// Enable Banking's own transaction_id can change between requests, so it is not used.
	id := t.EntryReference
	if id == "" {
		sum := sha256.Sum256([]byte(strings.Join([]string{date, t.Indicator, t.Amount.Amount, t.Amount.Currency, desc, payee}, "|")))
		id = "h" + base64.RawURLEncoding.EncodeToString(sum[:12])
		seen[id]++
		id = fmt.Sprintf("%s-%d", id, seen[id])
	}
	return transaction{
		Source: ebSource, SourceID: a.Hash + "/" + id, Account: ebAccounts + " " + a.Name, AccountKey: ebSource + ":" + a.Hash,
		Date: day, AmountMinor: minor, Currency: t.Amount.Currency, Description: desc, Payee: payee,
	}, nil
}
