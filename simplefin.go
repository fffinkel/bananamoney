package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// simplefin reads transactions from SimpleFIN Bridge (https://www.simplefin.org/protocol.html).
// We use it for Capital One.
type simplefin struct {
	base       string // access URL without the user and password
	user, pass string
	client     *http.Client
}

// newSimplefin takes the access URL that claiming a setup token prints.
func newSimplefin(accessURL string) (*simplefin, error) {
	u, err := url.Parse(strings.TrimSpace(accessURL))
	if err != nil || u.User == nil {
		return nil, errors.New("SimpleFIN access URL must look like https://USER:PASSWORD@HOST/PATH")
	}
	pass, _ := u.User.Password()
	s := &simplefin{user: u.User.Username(), pass: pass, client: &http.Client{Timeout: 2 * time.Minute}}
	// Kept apart, so the password never shows up in an error message or a log.
	u.User = nil
	s.base = strings.TrimSuffix(u.String(), "/")
	return s, nil
}

type sfAccounts struct {
	Errors   []string `json:"errors"`
	Accounts []struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Currency string `json:"currency"`
		Org      struct {
			Name string `json:"name"`
		} `json:"org"`
		Transactions []struct {
			ID          string `json:"id"`
			Posted      int64  `json:"posted"`
			Amount      string `json:"amount"`
			Description string `json:"description"`
			Payee       string `json:"payee"`
		} `json:"transactions"`
	} `json:"accounts"`
}

// fetch returns posted transactions since start. Pending ones are left out:
// they change, and Capital One does not send them anyway.
// warnings are problems SimpleFIN reports with a bank, such as a login it needs.
func (s *simplefin) fetch(ctx context.Context, start time.Time) (txns []transaction, warnings []string, err error) {
	q := url.Values{"start-date": {strconv.FormatInt(start.Unix(), 10)}}
	req, err := http.NewRequestWithContext(ctx, "GET", s.base+"/accounts?"+q.Encode(), nil)
	if err != nil {
		return nil, nil, err
	}
	req.SetBasicAuth(s.user, s.pass)
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("SimpleFIN answered %s", resp.Status)
	}
	var body sfAccounts
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, nil, fmt.Errorf("read SimpleFIN reply: %w", err)
	}
	for _, a := range body.Accounts {
		account := strings.TrimSpace(a.Org.Name + " " + a.Name)
		for _, t := range a.Transactions {
			minor, err := parseMinor(t.Amount)
			if err != nil {
				return nil, nil, fmt.Errorf("transaction %s: %w", t.ID, err)
			}
			txns = append(txns, transaction{
				Source:      "simplefin",
				SourceID:    a.ID + "/" + t.ID, // IDs are unique per account only
				Account:     account,
				AccountKey:  "simplefin:" + a.ID,
				Date:        time.Unix(t.Posted, 0).UTC(),
				AmountMinor: minor,
				Currency:    a.Currency,
				Description: t.Description,
				Payee:       t.Payee,
			})
		}
	}
	return txns, body.Errors, nil
}

// parseMinor turns "-12.3" into -1230. It refuses fractions of a cent rather than round them.
func parseMinor(s string) (int64, error) {
	neg := strings.HasPrefix(s, "-")
	whole, frac, _ := strings.Cut(strings.TrimLeft(s, "+-"), ".")
	frac = strings.TrimRight(frac, "0")
	if len(frac) > 2 {
		return 0, fmt.Errorf("amount %q has fractions of a cent", s)
	}
	frac += strings.Repeat("0", 2-len(frac))
	n, err := strconv.ParseInt(whole+frac, 10, 64)
	if err != nil || whole == "" {
		return 0, fmt.Errorf("amount %q is not a number", s)
	}
	if neg {
		n = -n
	}
	return n, nil
}
