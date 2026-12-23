package controlclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client talks to a external manager.
type Client struct {
	baseURL   string
	token     string
	userAgent string
	http      *http.Client
	// stream carries request bodies that are streams (UploadProjectSource). It
	// has no total timeout: an upload is as long as the file and the link are,
	// and DefaultTimeout would cut every large one off. The caller's ctx is the
	// only bound.
	stream *http.Client
}

// Option configures a Client, following the functional-options shape pkg/client
// and pkg/watcherclient already use.
type Option func(*Client)

// WithToken sets the bearer token this watcher authenticates with.
func WithToken(t string) Option { return func(c *Client) { c.token = t } }

// WithUserAgent names the caller.
//
// Not cosmetic: the CLI sign-in reads it to name the token it issues, so
// somebody with four of them can tell which machine to revoke.
func WithUserAgent(ua string) Option { return func(c *Client) { c.userAgent = ua } }

// WithTimeout bounds one request.
func WithTimeout(d time.Duration) Option {
	return func(c *Client) { c.http = &http.Client{Timeout: d} }
}

// DefaultTimeout bounds one request when the caller names no other.
//
// Named rather than written inline because it is half of a contract: the
// external manager's own handlers have to finish inside it, or the caller gives up
// first and throws away the answer — including the sentence saying what went
// wrong. The external manager asserts the other half of this against this
// constant, so the two cannot drift apart silently.
const DefaultTimeout = 20 * time.Second

// New builds a client. A request is bounded by default: a stalled external manager
// would otherwise hold the build worker that is waiting for a credential.
func New(baseURL string, opts ...Option) *Client {
	c := &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		http:    &http.Client{Timeout: DefaultTimeout},
		stream:  &http.Client{},
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// APIError carries the status code, so a caller can tell "you have no access to
// that repository" from "the external manager is down" without matching on message
// text — the mistake pkg/client and pkg/watcherclient both had to correct.
type APIError struct {
	Method     string
	Path       string
	StatusCode int
	Message    string

	// The fields below come from the error envelope and are empty when the
	// body is not one, or an older external manager left them out. Message
	// stays as it always was; these only add what it could not carry.

	// Code is the envelope's error code ("token_forbidden", "name_taken").
	Code string
	// Detail is the envelope's message alone, without the code in front.
	Detail string
	// Action, Target and Missing describe a refusal of a scoped token
	// (Code "token_forbidden"): the action that was asked for
	// ("project.deploy"), what it was asked on ("prod/api"), and what the
	// token lacks — "action" (it may not do that at all), "scope" (the
	// target is outside what it may touch) or "creator" (the person who made
	// the token no longer holds that permission). Target is spelled the
	// account slug, a namespace ("prod") or a project ("prod/api").
	Action  string
	Target  string
	Missing string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("control %s %s: %s (%d)", e.Method, e.Path, e.Message, e.StatusCode)
}

// StatusCode reports the HTTP status behind an error, or 0.
func StatusCode(err error) int {
	var e *APIError
	if asAPIError(err, &e) {
		return e.StatusCode
	}
	return 0
}

// CloneToken asks for a credential to clone repoURL on behalf of namespace.
func (c *Client) CloneToken(ctx context.Context, req CloneTokenRequest) (*CloneTokenResponse, error) {
	var out CloneTokenResponse
	if err := c.do(ctx, http.MethodPost, "/internal/v1/clone-token", true, req, &out); err != nil {
		return nil, err
	}
	if out.Token == "" {
		return nil, fmt.Errorf("control POST /internal/v1/clone-token: no token in the response")
	}
	return &out, nil
}

// ExchangeCLIToken turns the one-time code from a browser sign-in into an API
// token.
//
// Sent without a bearer, because the whole point is that the caller does not
// have one yet: the code and the verifier are the credential, and the verifier
// is what proves this is the process that started the sign-in.
func (c *Client) ExchangeCLIToken(ctx context.Context, code, verifier string) (*CLITokenResponse, error) {
	var out CLITokenResponse
	if err := c.do(ctx, http.MethodPost, "/auth/cli/token", false,
		CLITokenRequest{Code: code, Verifier: verifier}, &out); err != nil {
		return nil, err
	}
	if out.Token == "" {
		return nil, fmt.Errorf("control POST /auth/cli/token: no token in the response")
	}
	return &out, nil
}

// Account reads one account, which is what a CLI can use to check that its
// stored token still works.
//
// Deliberately not /apis/v1/me: that route requires a person, and a token is
// not one. A CLI asking "who am I" is asking which account it acts for.
func (c *Client) Account(ctx context.Context, slug string) (*AccountResponse, error) {
	var out AccountResponse
	if err := c.do(ctx, http.MethodGet, "/apis/v1/accounts/"+url.PathEscape(slug), true, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Token describes the bearer token in use (GET /apis/v1/token). An old server
// answers 404, and a login session (not an API token) answers 400
// token_required; callers treat both as "nothing to show".
func (c *Client) Token(ctx context.Context) (*TokenInfo, error) {
	var out TokenInfo
	if err := c.do(ctx, http.MethodGet, "/apis/v1/token", true, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RevokeToken revokes the bearer token in use (DELETE /apis/v1/token): a
// token may revoke itself, and nothing else. An old server answers 404; the
// caller then has to say the token is still live.
func (c *Client) RevokeToken(ctx context.Context) error {
	return c.do(ctx, http.MethodDelete, "/apis/v1/token", true, nil, nil)
}

// do is the one place a request is built, so a new call cannot forget the
// bearer, the limit on the response, or the error envelope.
func (c *Client) do(ctx context.Context, method, path string, auth bool, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}
	if auth && c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("control %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return newAPIError(method, path, resp.StatusCode, resp.Status, raw)
	}
	if out == nil {
		return nil
	}
	// A plain-text answer (a build log) is handed back as it is.
	if sp, ok := out.(*string); ok {
		*sp = string(raw)
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("control %s %s: response is not JSON: %w", method, path, err)
	}
	return nil
}

// errorEnvelope is the external manager's error body. Every field beyond code
// and message is optional.
type errorEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Action  string `json:"action"`
		Target  string `json:"target"`
		Missing string `json:"missing"`
	} `json:"error"`
}

// newAPIError is the one place an error response becomes an APIError, so the
// envelope's fields reach every call, streamed or not.
func newAPIError(method, path string, code int, status string, raw []byte) *APIError {
	e := &APIError{Method: method, Path: path, StatusCode: code, Message: messageFrom(raw, status)}
	var env errorEnvelope
	if json.Unmarshal(raw, &env) == nil {
		e.Code, e.Detail = env.Error.Code, env.Error.Message
		e.Action, e.Target, e.Missing = env.Error.Action, env.Error.Target, env.Error.Missing
	}
	return e
}

// messageFrom pulls the message out of the external manager's error envelope,
// falling back to the status line. The envelope is
// {"error":{"code":"...","message":"..."}}.
func messageFrom(raw []byte, status string) string {
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err == nil && env.Error.Message != "" {
		if env.Error.Code != "" {
			return env.Error.Code + ": " + env.Error.Message
		}
		return env.Error.Message
	}
	if len(raw) > 0 && len(raw) < 300 {
		return string(raw)
	}
	return status
}
