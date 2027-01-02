// Package board is the terminal version of the dashboard. It reads the outer
// loop API of a daemon on this machine.
package board

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/outer"
	"github.com/heruujoko/mobius-strip/internal/termtext"
)

const (
	requestTimeout  = 10 * time.Second
	maxResponseSize = 16 << 20
	maxErrorLength  = 300
)

var (
	errAuth        = errors.New("the API token is missing or wrong; set MOBIUS_API_TOKEN or daemon.api_token, then start mobius board again")
	errUnreachable = errors.New("daemon unreachable; start mobius outer and try again")
)

// Board is a board that is safe to draw.
type Board struct {
	outer.Board
	// names holds the ingester names as the API sent them, in the order of
	// Ingesters. Requests need the original, not the cleaned name.
	names []string
}

// MarshalJSON adds the original name of every ingester as run_name.
func (b *Board) MarshalJSON() ([]byte, error) {
	type ingester struct {
		outer.IngesterStatus
		RunName string `json:"run_name"`
	}
	view := struct {
		outer.Board
		Ingesters []ingester `json:"ingesters"` // hides the field of outer.Board
	}{Board: b.Board, Ingesters: []ingester{}}
	for i, in := range b.Ingesters {
		view.Ingesters = append(view.Ingesters, ingester{in, b.names[i]})
	}
	return json.Marshal(view)
}

// ErrorKind tells programs why a request failed: "auth", "unreachable" or "other".
func ErrorKind(err error) string {
	switch {
	case errors.Is(err, errAuth):
		return "auth"
	case errors.Is(err, errUnreachable):
		return "unreachable"
	}
	return "other"
}

// Client talks to the outer loop API. It cleans every text it returns.
type Client struct {
	base  *url.URL
	token string
	http  *http.Client
}

// NewClient returns a client for the daemon at rawURL, a loopback address.
func NewClient(rawURL, token string) (*Client, error) {
	base, err := loopbackURL(rawURL)
	if err != nil {
		return nil, err
	}
	return &Client{base: base, token: strings.TrimSpace(token), http: &http.Client{
		Timeout: requestTimeout,
		// No proxy: the token must only reach the daemon on this machine.
		// For the same reason, redirects are not followed.
		Transport:     &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: 3 * time.Second}).DialContext},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// loopbackURL follows the rule of the desktop window (desktop/proxy.go), which
// is a separate module and cannot share this code.
func loopbackURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return nil, errors.New("invalid daemon URL: use an HTTP loopback address such as http://127.0.0.1:7745")
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		if port := u.Port(); port != "" {
			u.Host = net.JoinHostPort("127.0.0.1", port)
		} else {
			u.Host = "127.0.0.1"
		}
	} else if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return nil, errors.New("daemon URL must use a loopback address such as http://127.0.0.1:7745")
	}
	u.Path = ""
	return u, nil
}

// URLFromAddr turns outer.http_addr into the address to connect to.
func URLFromAddr(addr string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("invalid outer.http_addr %q; use a host:port address, or pass --url", addr)
	}
	ip := net.ParseIP(host)
	switch {
	case host == "" || ip != nil && ip.IsUnspecified() && ip.To4() != nil:
		host = "127.0.0.1"
	case ip != nil && ip.IsUnspecified():
		host = "::1"
	case !strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback()):
		return "", fmt.Errorf("outer.http_addr %q is not a loopback address, and mobius board only connects to this machine; pass --url with a loopback address that reaches the daemon", addr)
	}
	return "http://" + net.JoinHostPort(host, port), nil
}

// Board returns the current board.
func (c *Client) Board(ctx context.Context) (*Board, error) {
	var b Board
	if err := c.do(ctx, http.MethodGet, "/v1/outer/board", nil, &b.Board); err != nil {
		return nil, err
	}
	for _, in := range b.Ingesters {
		b.names = append(b.names, in.Name)
	}
	cleanBoard(&b.Board)
	return &b, nil
}

// Settings returns the settings of the daemon.
func (c *Client) Settings(ctx context.Context) (*outer.SettingsView, error) {
	var s outer.SettingsView
	if err := c.do(ctx, http.MethodGet, "/v1/outer/settings", nil, &s); err != nil {
		return nil, err
	}
	cleanSettings(&s)
	return &s, nil
}

// Run asks the daemon to run an ingester now. The name is the original one.
func (c *Client) Run(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodPost, "/v1/outer/ingesters/"+url.PathEscape(name)+"/run", nil, nil)
}

// CreateProject creates a new project board.
func (c *Client) CreateProject(ctx context.Context, name, description string, mode domain.ProjectMode) (*domain.Project, error) {
	req := struct {
		Name        string             `json:"name"`
		Description string             `json:"description"`
		Mode        domain.ProjectMode `json:"mode,omitempty"`
	}{Name: name, Description: description, Mode: mode}
	var out domain.Project
	if err := c.do(ctx, http.MethodPost, "/v1/outer/projects", req, &out); err != nil {
		return nil, err
	}
	cleanProject(&out)
	return &out, nil
}

// UpdateProject updates one or more fields of an existing project board.
func (c *Client) UpdateProject(ctx context.Context, id string, name, description *string, mode *domain.ProjectMode) (*domain.Project, error) {
	req := struct {
		Name        *string             `json:"name,omitempty"`
		Description *string             `json:"description,omitempty"`
		Mode        *domain.ProjectMode `json:"mode,omitempty"`
	}{Name: name, Description: description, Mode: mode}
	var out domain.Project
	if err := c.do(ctx, http.MethodPatch, "/v1/outer/projects/"+url.PathEscape(id), req, &out); err != nil {
		return nil, err
	}
	cleanProject(&out)
	return &out, nil
}

// DeleteProject deletes a project board and unassigns its cards back to Loops.
func (c *Client) DeleteProject(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/v1/outer/projects/"+url.PathEscape(id), nil, nil)
}

// AssignCardProject manually moves a card to projectID (or "" for Loops).
func (c *Client) AssignCardProject(ctx context.Context, cardID, projectID string) error {
	req := struct {
		ProjectID string `json:"project_id"`
	}{ProjectID: projectID}
	return c.do(ctx, http.MethodPatch, "/v1/outer/cards/"+url.PathEscape(cardID)+"/project", req, nil)
}

// Repopulate queues a repopulate run globally or from a project board.
func (c *Client) Repopulate(ctx context.Context, projectID string) error {
	path := "/v1/outer/repopulate"
	if projectID != "" {
		path = "/v1/outer/projects/" + url.PathEscape(projectID) + "/repopulate"
	}
	return c.do(ctx, http.MethodPost, path, nil, nil)
}

// RunEnabled is Run for a name from outside: only the name of an enabled
// ingester is sent.
func (c *Client) RunEnabled(ctx context.Context, name string) error {
	b, err := c.Board(ctx)
	if err != nil {
		return err
	}
	i := slices.Index(b.names, name)
	if i < 0 {
		return fmt.Errorf("no ingester is named %q", termtext.Line(name))
	}
	if !b.Ingesters[i].Enabled {
		return fmt.Errorf("the ingester %q is disabled; enable it in AGENTS.md", termtext.Line(name))
	}
	return c.Run(ctx, name)
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		payload, err := json.Marshal(in)
		if err != nil {
			return errors.New("cannot encode the request")
		}
		body = bytes.NewReader(payload)
	} else if method == http.MethodPost || method == http.MethodPatch || method == http.MethodPut {
		body = strings.NewReader("{}")
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base.String()+path, body)
	if err != nil {
		return errors.New("cannot build the request; check the arguments")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return errUnreachable
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return errAuth
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize+1))
	if err != nil {
		return errUnreachable
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var failure struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &failure)
		message := []rune(strings.TrimSpace(termtext.Line(failure.Error)))
		if len(message) > maxErrorLength {
			message = append(message[:maxErrorLength], '…')
		}
		if len(message) == 0 {
			return fmt.Errorf("request failed (%d)", resp.StatusCode)
		}
		return errors.New(string(message))
	}
	if len(data) > maxResponseSize {
		return fmt.Errorf("the answer is larger than %d MB", maxResponseSize>>20)
	}
	if out == nil {
		return nil
	}
	if json.Unmarshal(data, out) != nil {
		return fmt.Errorf("unexpected answer; check that mobius outer is the program at %s", c.base.Host)
	}
	return nil
}

func cleanAll(fields ...*string) {
	for _, f := range fields {
		*f = termtext.Line(*f)
	}
}

func cleanProject(p *domain.Project) {
	cleanAll(&p.ID, &p.Name)
	p.Mode = domain.ProjectMode(termtext.Line(string(p.Mode)))
	p.Description = termtext.Text(p.Description)
}

func cleanBoard(b *outer.Board) {
	cleanAll(&b.Error, &b.Repopulate.LastError)
	for i := range b.Columns {
		col := &b.Columns[i]
		cleanAll(&col.ID, &col.Title)
		for j := range col.Cards {
			c := &col.Cards[j]
			cleanAll(&c.ID, &c.GradeReason, &c.Title, &c.SourceRef, &c.URL, &c.Author, &c.Ingester, &c.ProjectID)
			c.Grade = domain.Grade(termtext.Line(string(c.Grade)))
			c.Body = termtext.Text(c.Body)
		}
	}
	for i := range b.Ingesters {
		in := &b.Ingesters[i]
		cleanAll(&in.Name, &in.State, &in.Error)
		if in.LastRun != nil {
			cleanAll(&in.LastRun.Status, &in.LastRun.Error)
		}
	}
	for i := range b.Projects {
		p := &b.Projects[i]
		cleanAll(&p.ID, &p.Name)
		p.Mode = domain.ProjectMode(termtext.Line(string(p.Mode)))
		p.Description = termtext.Text(p.Description)
	}
}

func cleanSettings(s *outer.SettingsView) {
	g := &s.General
	ig := &s.Ingester
	cleanAll(
		&s.ConfigDir,
		&g.GradingModel, &g.HTTPAddr, &g.DBPath,
		&ig.Dir, &ig.Harness, &ig.Model, &ig.Schedule, &ig.SettingsSource, &ig.AgentsSource,
		&s.Grading.Source,
	)
	s.Grading.Text = termtext.Text(s.Grading.Text)
	for i := range s.Ingesters {
		in := &s.Ingesters[i]
		cleanAll(&in.Name, &in.File, &in.SkillSource, &in.Error)
		for j := range in.AllowedCommands {
			cleanAll(&in.AllowedCommands[j])
		}
		for j := range in.MCPServers {
			cleanAll(&in.MCPServers[j])
		}
		for j := range in.AllowedTools {
			cleanAll(&in.AllowedTools[j])
		}
		in.Skill = termtext.Text(in.Skill)
	}
}
