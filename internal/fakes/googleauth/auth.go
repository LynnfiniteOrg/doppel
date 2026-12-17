package googleauth

import (
	"crypto/rsa"
	"crypto/x509"
	_ "embed"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

const Key = "google-sign-in"

const (
	TokenHost    = "oauth2.googleapis.com"
	AccountsHost = "accounts.google.com"
	UserinfoHost = "openidconnect.googleapis.com"
)

const StateName = "google-sign-in.json"

//go:embed service-account-key.pem
var KeyPEM string

var PrivateKey = mustKey(KeyPEM)

func mustKey(s string) *rsa.PrivateKey {
	block, _ := pem.Decode([]byte(s))
	if block == nil {
		panic("googleauth: bad service account key")
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		panic("googleauth: " + err.Error())
	}
	return k.(*rsa.PrivateKey)
}

func ClientEmail(project string) string {
	return "firebase-adminsdk-doppel@" + project + ".iam.gserviceaccount.com"
}

type User struct {
	Email string `json:"email"`
	Name  string `json:"name,omitempty"`
	Sub   string `json:"sub,omitempty"`
}

var DefaultUser = User{Email: "doppel-user@example.com", Name: "Doppel User"}

type Auth struct {
	mu         sync.Mutex
	dir        string
	refs       int
	clock      func() time.Time
	data       data
	projects   map[string]bool
	tokenURLs  []string
	users      []User
	userSignIn bool
	saIssued   map[string]int64
}

type data struct {
	Counter int64             `json:"counter"`
	Codes   map[string]*grant `json:"codes,omitempty"`
	Refresh map[string]*grant `json:"refresh_tokens,omitempty"`
	Access  map[string]*grant `json:"access_tokens,omitempty"`
	Next    *next             `json:"next,omitempty"`
}

type grant struct {
	Client      string   `json:"client_id"`
	Email       string   `json:"email"`
	Sub         string   `json:"sub"`
	Name        string   `json:"name,omitempty"`
	Scope       string   `json:"scope"`
	RedirectURI string   `json:"redirect_uri,omitempty"`
	Challenge   string   `json:"code_challenge,omitempty"`
	Method      string   `json:"code_challenge_method,omitempty"`
	Nonce       string   `json:"nonce,omitempty"`
	Offline     bool     `json:"offline,omitempty"`
	Refresh     string   `json:"refresh_token,omitempty"`
	Tokens      []string `json:"tokens,omitempty"`
	Issued      int64    `json:"issued,omitempty"`
	Used        bool     `json:"used,omitempty"`
	Revoked     bool     `json:"revoked,omitempty"`
}

type next struct {
	User  string `json:"user,omitempty"`
	Error string `json:"error,omitempty"`
}

var (
	openMu sync.Mutex
	opened = map[string]*Auth{}
)

func Open(fakesDir string, clock func() time.Time) (*Auth, error) {
	dir, err := filepath.Abs(fakesDir)
	if err != nil {
		return nil, err
	}
	openMu.Lock()
	defer openMu.Unlock()
	if a := opened[dir]; a != nil {
		a.refs++
		return a, nil
	}
	a := &Auth{dir: dir, refs: 1, clock: clock, projects: map[string]bool{}, saIssued: map[string]int64{}}
	b, err := os.ReadFile(filepath.Join(dir, StateName))
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(b, &a.data); err != nil {
			return nil, fmt.Errorf("google sign-in state: %w", err)
		}
	}
	a.data.init()
	opened[dir] = a
	return a, nil
}

func (d *data) init() {
	if d.Codes == nil {
		d.Codes = map[string]*grant{}
	}
	if d.Refresh == nil {
		d.Refresh = map[string]*grant{}
	}
	if d.Access == nil {
		d.Access = map[string]*grant{}
	}
}

func (d *data) empty() bool {
	return d.Counter == 0 && len(d.Codes) == 0 && len(d.Refresh) == 0 && len(d.Access) == 0 && d.Next == nil
}

func (a *Auth) Close() error {
	openMu.Lock()
	a.refs--
	last := a.refs == 0
	if last {
		delete(opened, a.dir)
	}
	openMu.Unlock()
	if !last {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.data.empty() {
		return nil
	}
	b, err := json.MarshalIndent(a.data, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(a.dir, StateName), append(b, '\n'), 0o644)
}

func (a *Auth) AddServiceAccount(project, tokenURL string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.projects[project] = true
	if tokenURL != "" && !slices.Contains(a.tokenURLs, tokenURL) {
		a.tokenURLs = append(a.tokenURLs, tokenURL)
	}
}

func (a *Auth) EnableUserSignIn(users []User) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.userSignIn = true
	for _, u := range users {
		if !slices.ContainsFunc(a.users, func(o User) bool { return o.Email == u.Email }) {
			a.users = append(a.users, u)
		}
	}
}

func (a *Auth) UserSignIn() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.userSignIn
}

type Reply struct {
	Status      int
	Header      http.Header
	Body        []byte
	ContentType string
	Request     any
	Response    any
	Stray       bool
}

func jsonReply(status int, v any) Reply {
	b, _ := json.Marshal(v)
	return Reply{Status: status, Body: b, ContentType: "application/json; charset=UTF-8"}
}

func oauthError(code, description string) Reply {
	return jsonReply(400, map[string]string{"error": code, "error_description": description})
}
