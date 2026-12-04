// Package identity lets an agent act as a GitHub App instead of the user: it mints the app's installation tokens and
// hands them to gh and git through the environment, never through arguments, which end up in logs and error messages.
package identity

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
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
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/leodnlv/vteam/internal/config"
	"github.com/leodnlv/vteam/internal/execx"
	"github.com/leodnlv/vteam/internal/platform"
)

// renewBefore is how long before it expires a cached installation token is replaced. Tokens last an hour.
const renewBefore = 5 * time.Minute

// Bot is the GitHub user a GitHub App acts as, e.g. "vteam-bot[bot]".
type Bot struct {
	Login string
	Email string
}

// GitHubApp mints installation tokens for the repository the origin remote points at. Everything it learns from
// GitHub is fetched on first use and cached, and the token is renewed shortly before it expires.
type GitHubApp struct {
	AppID int64
	Key   *rsa.PrivateKey
	// Exec runs git and ssh as the user, to read the origin remote.
	Exec execx.Runner
	Dir  string
	HTTP *http.Client
	Now  func() time.Time
	// API is the REST API root; empty means the one of the origin remote's host.
	API string

	mu           sync.Mutex
	origin       platform.Origin
	installation int64
	slug         string
	bot          Bot
	token        string
	expires      time.Time
}

// NewGitHubApp reads the app's private key. A relative key path is relative to dir.
func NewGitHubApp(cfg config.GitHubApp, dir string, exec execx.Runner) (*GitHubApp, error) {
	keyPath, err := expandPath(cfg.PrivateKey, dir)
	if err != nil {
		return nil, err
	}
	key, err := readKey(keyPath)
	if err != nil {
		return nil, err
	}
	return &GitHubApp{AppID: cfg.AppID, Key: key, Exec: exec, Dir: dir, HTTP: &http.Client{Timeout: 30 * time.Second}, Now: time.Now}, nil
}

func expandPath(p, dir string) (string, error) {
	if rest, ok := strings.CutPrefix(p, "~/"); ok || p == "~" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, rest), nil
	}
	if filepath.IsAbs(p) {
		return p, nil
	}
	return filepath.Join(dir, p), nil
}

func readKey(keyPath string) (*rsa.PrivateKey, error) {
	data, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, fmt.Errorf("read the GitHub App private key: %w", err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("GitHub App private key %s is not a PEM file", keyPath)
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse the GitHub App private key %s: %w", keyPath, err)
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("GitHub App private key %s is not an RSA key", keyPath)
	}
	return key, nil
}

func apiRoot(host string) string {
	if strings.EqualFold(host, "github.com") {
		return "https://api.github.com"
	}
	return "https://" + host + "/api/v3"
}

// jwt is the app's own credential, good for ten minutes, which only reaches /app endpoints. The issued-at time is
// a minute in the past to allow for clock drift.
func (a *GitHubApp) jwt() (string, error) {
	now := a.Now()
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(map[string]int64{"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(9 * time.Minute).Unix(), "iss": a.AppID})
	if err != nil {
		return "", err
	}
	signed := header + "." + enc.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signed))
	sig, err := rsa.SignPKCS1v15(rand.Reader, a.Key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return signed + "." + enc.EncodeToString(sig), nil
}

// apiError is a non-2xx answer from the GitHub API.
type apiError struct {
	Method, Path string
	Status       int
	Message      string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("GitHub API %s %s: %d %s", e.Method, e.Path, e.Status, e.Message)
}

func (a *GitHubApp) call(ctx context.Context, method, apiPath, bearer string, body, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.API+apiPath, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Authorization", "Bearer "+bearer)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("GitHub API %s %s: %w", method, apiPath, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &e)
		if e.Message == "" {
			e.Message = http.StatusText(resp.StatusCode)
		}
		return &apiError{Method: method, Path: apiPath, Status: resp.StatusCode, Message: e.Message}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("GitHub API %s %s: parse the answer: %w", method, apiPath, err)
	}
	return nil
}

// setup finds the repository, the app's installation on it, and the app's slug. Failures are not cached.
func (a *GitHubApp) setup(ctx context.Context) error {
	if a.installation != 0 {
		return nil
	}
	origin, err := platform.ReadOrigin(ctx, a.Exec, a.Dir)
	if err != nil {
		return err
	}
	if a.API == "" {
		a.API = apiRoot(origin.Host)
	}
	jwt, err := a.jwt()
	if err != nil {
		return err
	}
	var inst struct {
		ID int64 `json:"id"`
	}
	if err := a.call(ctx, http.MethodGet, "/repos/"+origin.Path+"/installation", jwt, nil, &inst); err != nil {
		if apiErr, ok := errors.AsType[*apiError](err); ok && apiErr.Status == http.StatusNotFound {
			return fmt.Errorf("GitHub App %d is not installed on %s: install it from the app's settings page", a.AppID, origin.Path)
		}
		return err
	}
	var app struct {
		Slug string `json:"slug"`
	}
	if err := a.call(ctx, http.MethodGet, "/app", jwt, nil, &app); err != nil {
		return err
	}
	a.origin, a.installation, a.slug = origin, inst.ID, app.Slug
	return nil
}

func (a *GitHubApp) currentToken(ctx context.Context) (string, error) {
	if err := a.setup(ctx); err != nil {
		return "", err
	}
	if a.token != "" && a.Now().Add(renewBefore).Before(a.expires) {
		return a.token, nil
	}
	jwt, err := a.jwt()
	if err != nil {
		return "", err
	}
	var minted struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	body := map[string][]string{"repositories": {path.Base(a.origin.Path)}}
	if err := a.call(ctx, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", a.installation), jwt, body, &minted); err != nil {
		return "", err
	}
	a.token, a.expires = minted.Token, minted.ExpiresAt
	return a.token, nil
}

// Token returns an installation token valid for at least renewBefore, minting one when needed.
func (a *GitHubApp) Token(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.currentToken(ctx)
}

// Bot returns the user the app commits and comments as. Its noreply email links commits to the bot's account.
func (a *GitHubApp) Bot(ctx context.Context) (Bot, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.bot.Login != "" {
		return a.bot, nil
	}
	token, err := a.currentToken(ctx)
	if err != nil {
		return Bot{}, err
	}
	login := a.slug + "[bot]"
	var user struct {
		ID int64 `json:"id"`
	}
	if err := a.call(ctx, http.MethodGet, "/users/"+url.PathEscape(login), token, nil, &user); err != nil {
		return Bot{}, err
	}
	noreplyHost := "users.noreply." + a.origin.Host
	a.bot = Bot{Login: login, Email: fmt.Sprintf("%d+%s@%s", user.ID, login, noreplyHost)}
	return a.bot, nil
}

// Login names the bot, for the run log. It also proves the app's settings work before the agent does any work.
func (a *GitHubApp) Login(ctx context.Context) (string, error) {
	bot, err := a.Bot(ctx)
	return bot.Login, err
}

// pushConfig is git configuration, passed through GIT_CONFIG_* variables, that sends origin's fetches and pushes over
// HTTPS with the token, whatever transport origin uses. Credential helpers are switched off: if the token were
// rejected, a helper would answer with the user's own credentials and the push would go out as the user.
func (a *GitHubApp) pushConfig(ctx context.Context) ([]string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	token, err := a.currentToken(ctx)
	if err != nil {
		return nil, err
	}
	httpsURL := "https://" + a.origin.Host + "/" + a.origin.Path + ".git"
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	return gitConfigEnv(
		"credential.helper", "",
		"credential.https://"+a.origin.Host+".helper", "",
		"url."+httpsURL+".insteadOf", a.origin.URL,
		"http.https://"+a.origin.Host+"/.extraheader", "AUTHORIZATION: basic "+basic,
	), nil
}

func gitConfigEnv(pairs ...string) []string {
	env := []string{fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(pairs)/2), "GIT_TERMINAL_PROMPT=0"}
	for i := 0; i < len(pairs); i += 2 {
		n := i / 2
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", n, pairs[i]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", n, pairs[i+1]))
	}
	return env
}
