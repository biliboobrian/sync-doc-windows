package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Entry mirrors the server's file entry. Mtime is in Unix milliseconds.
type Entry struct {
	Path    string `json:"path"`
	Dir     bool   `json:"dir"`
	Size    int64  `json:"size"`
	Mtime   int64  `json:"mtime"`
	Hash    string `json:"hash"`
	Deleted bool   `json:"deleted"`
	Seq     int64  `json:"seq"`
}

type ChangesResp struct {
	Cursor int64 `json:"cursor"`
	More   bool  `json:"more"`
	// Reset: Changes is a full snapshot of what the user can see (rights
	// changed, or the server was restored from a backup when Restore is set).
	Reset   bool    `json:"reset"`
	Restore bool    `json:"restore"`
	Changes []Entry `json:"changes"`
	// The user's rights (absent with servers older than 0.2: no restriction).
	Admin bool       `json:"admin"`
	Perms []PermRule `json:"perms"`
}

var (
	ErrUnauthorized = errors.New("session expirée, reconnectez-vous")
	ErrNotFound     = errors.New("introuvable sur le serveur")
	ErrForbidden    = errors.New("dossier en lecture seule")
)

// ConflictError is returned when the server version differs from the expected base.
type ConflictError struct{ Current *Entry }

func (e *ConflictError) Error() string { return "conflit avec la version du serveur" }

// APIError is a non-network error returned by the server.
type APIError struct {
	Status int
	Msg    string
}

func (e *APIError) Error() string { return fmt.Sprintf("serveur : %s (%d)", e.Msg, e.Status) }

type Client struct {
	Base  string
	Token string
	HTTP  *http.Client
}

func NewClient(base, token string) *Client {
	return &Client{
		Base:  strings.TrimRight(base, "/"),
		Token: token,
		HTTP: &http.Client{Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			ResponseHeaderTimeout: 3 * time.Minute,
			IdleConnTimeout:       90 * time.Second,
			MaxIdleConnsPerHost:   4,
		}},
	}
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

func (c *Client) req(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	r, err := http.NewRequestWithContext(ctx, method, c.Base+path, body)
	if err != nil {
		return nil, err
	}
	if c.Token != "" {
		r.Header.Set("Authorization", "Bearer "+c.Token)
	}
	r.Header.Set("User-Agent", "SyncDoc-Windows")
	return r, nil
}

// check turns non-2xx responses into typed errors. It consumes the body on error.
func check(resp *http.Response) error {
	if resp.StatusCode < 300 {
		return nil
	}
	defer resp.Body.Close()
	var body struct {
		Error   string `json:"error"`
		Current *Entry `json:"current"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body)
	switch resp.StatusCode {
	case 401:
		return ErrUnauthorized
	case 403:
		return ErrForbidden
	case 404:
		return ErrNotFound
	case 409:
		return &ConflictError{Current: body.Current}
	}
	if body.Error == "" {
		body.Error = resp.Status
	}
	return &APIError{Status: resp.StatusCode, Msg: body.Error}
}

func (c *Client) doJSON(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	r, err := c.req(ctx, method, path, body)
	if err != nil {
		return err
	}
	if in != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(r)
	if err != nil {
		return err
	}
	if err := check(resp); err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Login returns a device token.
func Login(ctx context.Context, base, user, password, device string) (string, error) {
	c := NewClient(base, "")
	var out struct {
		Token string `json:"token"`
	}
	err := c.doJSON(ctx, "POST", "/api/login", map[string]string{"username": user, "password": password, "device": device}, &out)
	if errors.Is(err, ErrUnauthorized) {
		return "", errors.New("identifiant ou mot de passe incorrect")
	}
	return out.Token, err
}

func (c *Client) Logout(ctx context.Context) error {
	return c.doJSON(ctx, "POST", "/api/logout", nil, nil)
}

type Me struct {
	Username string `json:"username"`
	Files    int64  `json:"files"`
	Bytes    int64  `json:"bytes"`
}

func (c *Client) Me(ctx context.Context) (*Me, error) {
	var m Me
	return &m, c.doJSON(ctx, "GET", "/api/me", nil, &m)
}

func (c *Client) Changes(ctx context.Context, since int64, wait int) (*ChangesResp, error) {
	var out ChangesResp
	err := c.doJSON(ctx, "GET", "/api/changes?since="+strconv.FormatInt(since, 10)+"&wait="+strconv.Itoa(wait), nil, &out)
	return &out, err
}

// Download writes the file to w and returns the SHA-256 of what was received.
func (c *Client) Download(ctx context.Context, path string, w io.Writer) (string, error) {
	r, err := c.req(ctx, "GET", "/api/files/"+escapePath(path), nil)
	if err != nil {
		return "", err
	}
	resp, err := c.HTTP.Do(r)
	if err != nil {
		return "", err
	}
	if err := check(resp); err != nil {
		return "", err
	}
	defer resp.Body.Close()
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(w, h), resp.Body); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Upload sends content. base: nil = unconditional, "" = must not exist, otherwise expected server hash.
func (c *Client) Upload(ctx context.Context, path string, body io.Reader, size, mtime int64, hash string, base *string) (*Entry, error) {
	q := "?mtime=" + strconv.FormatInt(mtime, 10)
	if base != nil {
		q += "&base=" + url.QueryEscape(*base)
	}
	r, err := c.req(ctx, "PUT", "/api/files/"+escapePath(path)+q, body)
	if err != nil {
		return nil, err
	}
	r.ContentLength = size
	if hash != "" {
		r.Header.Set("X-Content-Hash", hash)
	}
	r.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.HTTP.Do(r)
	if err != nil {
		return nil, err
	}
	if err := check(resp); err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var e Entry
	return &e, json.NewDecoder(resp.Body).Decode(&e)
}

func (c *Client) Mkdir(ctx context.Context, path string) error {
	return c.doJSON(ctx, "POST", "/api/mkdir", map[string]string{"path": path}, nil)
}

func (c *Client) Delete(ctx context.Context, path string, base *string) error {
	q := ""
	if base != nil {
		q = "?base=" + url.QueryEscape(*base)
	}
	return c.doJSON(ctx, "DELETE", "/api/files/"+escapePath(path)+q, nil, nil)
}

func (c *Client) Share(ctx context.Context, path string) (string, error) {
	var out struct {
		URL string `json:"url"`
	}
	err := c.doJSON(ctx, "POST", "/api/shares", map[string]any{"path": path}, &out)
	return out.URL, err
}
