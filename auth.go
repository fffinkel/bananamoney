package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"strconv"
	"strings"
	"time"
)

const (
	cookieName = "session"
	sessionAge = 30 * 24 * time.Hour
)

// auth checks the one shared password and signs session cookies with key.
type auth struct {
	password []byte
	key      []byte
	now      func() time.Time
}

func newAuth(password string, key []byte) *auth {
	return &auth{password: []byte(password), key: key, now: time.Now}
}

func (a *auth) checkPassword(p string) bool {
	return subtle.ConstantTimeCompare([]byte(p), a.password) == 1
}

// newSession returns a cookie value: its expiry time and a signature of it.
func (a *auth) newSession() string {
	expires := strconv.FormatInt(a.now().Add(sessionAge).Unix(), 10)
	return expires + "." + a.sign(expires)
}

func (a *auth) validSession(value string) bool {
	expires, sig, ok := strings.Cut(value, ".")
	if !ok || !hmac.Equal([]byte(sig), []byte(a.sign(expires))) {
		return false
	}
	unix, err := strconv.ParseInt(expires, 10, 64)
	return err == nil && a.now().Unix() < unix
}

func (a *auth) sign(s string) string {
	m := hmac.New(sha256.New, a.key)
	m.Write([]byte(s))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}
