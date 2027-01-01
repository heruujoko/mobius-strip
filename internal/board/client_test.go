package board

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/heruujoko/mobius-strip/internal/domain"
	"github.com/heruujoko/mobius-strip/internal/outer"
)

// hostile holds one of everything that must not reach the terminal. "SAFE"
// stands at both ends to prove that the text around it stays.
const hostile = "SAFE\x1b[2J\x1b]52;c;ZXZpbA==\x07\x1bPq\x1b\\\u009b31m\u009d0;t\u009c\x00\x08\x7f\u0085\u061c\u200e\u202e\u2066\u2069\u200b\U000e0041\tSAFE"

func testClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	c, err := NewClient(server.URL, "secret")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestLoopbackURL(t *testing.T) {
	// These include the cases of the desktop window.
	for raw, want := range map[string]string{
		"http://127.0.0.1:7745":  "http://127.0.0.1:7745",
		"http://127.0.0.1:7745/": "http://127.0.0.1:7745",
		"http://localhost:7745":  "http://127.0.0.1:7745",
		"http://LOCALHOST":       "http://127.0.0.1",
		"http://[::1]:7745":      "http://[::1]:7745",
	} {
		if u, err := loopbackURL(raw); err != nil || u.String() != want {
			t.Errorf("%q: got %v, %v; want %q", raw, u, err, want)
		}
	}
	for _, raw := range []string{"https://127.0.0.1:7745", "http://example.com", "http://127.0.0.1.evil.test", "http://0.0.0.0:7745", "http://user:pass@127.0.0.1", "http://127.0.0.1/path", "http://127.0.0.1/?x=1", "", "127.0.0.1:7745"} {
		if _, err := loopbackURL(raw); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}

func TestURLFromAddr(t *testing.T) {
	for addr, want := range map[string]string{
		"127.0.0.1:7745": "http://127.0.0.1:7745",
		"localhost:1":    "http://localhost:1",
		"0.0.0.0:7745":   "http://127.0.0.1:7745",
		":7745":          "http://127.0.0.1:7745",
		"[::]:7745":      "http://[::1]:7745",
		"[::1]:7745":     "http://[::1]:7745",
	} {
		got, err := URLFromAddr(addr)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", addr, got, err, want)
		}
		if _, err := NewClient(got, ""); err != nil {
			t.Errorf("%q: %v", got, err)
		}
	}
	for _, addr := range []string{"192.168.1.5:7745", "example.com:7745", "7745"} {
		if _, err := URLFromAddr(addr); err == nil || !strings.Contains(err.Error(), "--url") {
			t.Errorf("%q: want an error that names --url, got %v", addr, err)
		}
	}
}

// fill sets every text in v to the hostile one, so a new API field that nobody
// cleans fails the test below.
func fill(v reflect.Value) {
	switch v.Kind() {
	case reflect.String:
		v.SetString(hostile)
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			return
		}
		for i := range v.NumField() {
			fill(v.Field(i))
		}
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(v.Elem())
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 2, 2))
		fill(v.Index(0))
		fill(v.Index(1))
	case reflect.Map:
		v.Set(reflect.ValueOf(map[string]any{hostile: hostile, "list": []any{hostile, map[string]any{hostile: hostile}}}))
	}
}

func checkClean(t *testing.T, where, text string) {
	t.Helper()
	for _, r := range text {
		if r != '\n' && unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			t.Fatalf("%s: %U reached %q", where, r, text)
		}
	}
	for _, payload := range []string{"ZXZpbA", "[2J", "31m", "0;t"} {
		if strings.Contains(text, payload) {
			t.Fatalf("%s: sequence payload %q reached %q", where, payload, text)
		}
	}
}

func walk(t *testing.T, where string, v reflect.Value) {
	t.Helper()
	switch v.Kind() {
	case reflect.String:
		checkClean(t, where, v.String())
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			return
		}
		for i := range v.NumField() {
			walk(t, where+"."+v.Type().Field(i).Name, v.Field(i))
		}
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			walk(t, where, v.Elem())
		}
	case reflect.Slice:
		for i := range v.Len() {
			walk(t, where, v.Index(i))
		}
	case reflect.Map:
		for _, key := range v.MapKeys() {
			walk(t, where+" key", key)
			walk(t, where, v.MapIndex(key))
		}
	}
}

func hostileAPI(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v1/outer/settings" {
		var s outer.SettingsView
		fill(reflect.ValueOf(&s).Elem())
		json.NewEncoder(w).Encode(s)
		return
	}
	var b outer.Board
	fill(reflect.ValueOf(&b).Elem())
	b.Columns[0].ID = "outer"
	// Keep Card[0] on Loops (ProjectID="") so TUI tests open hostile details on Loops,
	// while Card[1] retains hostile ProjectID so TestEveryFieldIsCleaned verifies cleaning it.
	b.Columns[0].Cards[0].ProjectID = ""
	json.NewEncoder(w).Encode(b)
}

func TestEveryFieldIsCleaned(t *testing.T) {
	c := testClient(t, hostileAPI)
	b, err := c.Board(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	walk(t, "Board", reflect.ValueOf(b.Board))
	if card := b.Columns[0].Cards[0]; !strings.HasPrefix(card.Title, "SAFE") || !strings.HasSuffix(card.Title, "SAFE") {
		t.Errorf("the text around the sequences is gone: %q", card.Title)
	}
	if b.names[0] != hostile {
		t.Errorf("the original name is lost: %q", b.names[0])
	}
	s, err := c.Settings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	walk(t, "Settings", reflect.ValueOf(*s))
}

func TestOnlyLongTextsKeepLineBreaks(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/outer/settings" {
			io.WriteString(w, `{"ingester":{"model":"a\nb","harness":"a\nb"},"ingesters":[{"skill":"a\nb","file":"a\nb"}],"grading":{"text":"a\nb"}}`)
			return
		}
		io.WriteString(w, `{"columns":[{"id":"outer","cards":[{"title":"a\nb","body":"a\nb","grade_reason":"a\nb","project_id":"p\n1"}]}],"projects":[{"id":"p\n1","name":"a\nb","description":"a\nb","mode":"a\nb"}],"repopulate":{"last_error":"a\nb"}}`)
	})
	b, _ := c.Board(context.Background())
	if card := b.Columns[0].Cards[0]; card.Title != "a b" || card.Body != "a\nb" || card.GradeReason != "a b" || card.ProjectID != "p 1" {
		t.Errorf("card %+v", card)
	}
	if len(b.Projects) != 1 || b.Projects[0].Name != "a b" || b.Projects[0].Description != "a\nb" || b.Projects[0].ID != "p 1" || string(b.Projects[0].Mode) != "a b" {
		t.Errorf("projects %+v", b.Projects)
	}
	if b.Repopulate.LastError != "a b" {
		t.Errorf("repopulate %+v", b.Repopulate)
	}
	s, _ := c.Settings(context.Background())
	if in := s.Ingesters[0]; in.Skill != "a\nb" || in.File != "a b" || s.Ingester.Model != "a b" || s.Ingester.Harness != "a b" || s.Grading.Text != "a\nb" {
		t.Errorf("settings %+v", s)
	}
}

func TestRunRequest(t *testing.T) {
	var got string
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = strings.Join([]string{r.Method, r.RequestURI, r.Header.Get("Content-Type"), r.Header.Get("Authorization"), string(body)}, " ")
		w.WriteHeader(http.StatusAccepted)
	})
	if err := c.Run(context.Background(), "a/b\x1b?#"); err != nil {
		t.Fatal(err)
	}
	if want := "POST /v1/outer/ingesters/a%2Fb%1B%3F%23/run application/json Bearer secret {}"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestRequestErrors(t *testing.T) {
	status, body := 0, ""
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stolen" {
			t.Error("followed a redirect")
		}
		w.Header().Set("Location", "/stolen")
		w.WriteHeader(status)
		io.WriteString(w, body)
	})
	for _, tc := range []struct {
		status     int
		body, want string
	}{
		{401, "", "MOBIUS_API_TOKEN"},
		{302, "", "request failed (302)"},
		{500, "<html>", "request failed (500)"},
		{409, `{"error":"busy\u001b[31m\u202e\nnow"}`, "busy now"},
		{500, `{"error":"` + strings.Repeat("x", 5000) + `"}`, strings.Repeat("x", maxErrorLength) + "…"},
		{200, "<html>", "unexpected answer"},
		{200, `{"error":"` + strings.Repeat("x", maxResponseSize) + `"}`, "larger than 16 MB"},
	} {
		status, body = tc.status, tc.body
		_, err := c.Board(context.Background())
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%d: got %.400v, want %q", tc.status, err, tc.want)
			continue
		}
		checkClean(t, "error", err.Error())
		if strings.Contains(err.Error(), "secret") || len(err.Error()) > 1000 {
			t.Errorf("%d: bad message %.400v", tc.status, err)
		}
	}
}

func TestProxyIsIgnored(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "{}") })
	if c.http.Transport.(*http.Transport).Proxy != nil {
		t.Error("the client uses a proxy")
	}
}

func TestUnreachable(t *testing.T) {
	server := httptest.NewServer(nil)
	server.Close()
	c, err := NewClient(server.URL, "secret")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Board(context.Background()); !errors.Is(err, errUnreachable) {
		t.Errorf("got %v", err)
	}
}

func TestSourceURL(t *testing.T) {
	for _, raw := range []string{"https://github.com/a/b/issues/1", "http://localhost:3000/x?y=1#z"} {
		if got, err := sourceURL(raw); err != nil || got != raw {
			t.Errorf("%q: got %q, %v", raw, got, err)
		}
	}
	for _, raw := range []string{"", "github.com/a", "/etc/passwd", "file:///etc/passwd", "javascript:alert(1)", "https:///path", "https://:80/", "http:opaque", "--help", "ssh://host/x", "https://a b/"} {
		if got, err := sourceURL(raw); err == nil {
			t.Errorf("accepted %q as %q", raw, got)
		}
	}
}

func TestBoardJSON(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"error":"a\u001b[2Jb","columns":[{"id":"outer"}],"ingesters":[{"name":"x/\u202ey","enabled":true,"state":"waiting"}]}`))
	})
	b, err := c.Board(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Error     string
		Columns   []struct{ ID string }
		Ingesters []struct {
			Name, State string
			Enabled     bool
			RunName     string `json:"run_name"`
		}
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Error != "ab" || len(got.Columns) != 1 || got.Columns[0].ID != "outer" || len(got.Ingesters) != 1 {
		t.Fatalf("got %s", data)
	}
	if in := got.Ingesters[0]; in.Name != "x/y" || in.RunName != "x/\u202ey" || in.State != "waiting" || !in.Enabled {
		t.Errorf("got %+v", in)
	}
}

func TestRunEnabled(t *testing.T) {
	var runs []string
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			runs = append(runs, r.URL.Path)
		}
		w.Write([]byte(`{"ingesters":[{"name":"on\u202e","enabled":true},{"name":"off"}]}`))
	})
	for name, want := range map[string]string{"off": "disabled", "on": "no ingester", "../x": "no ingester"} {
		if err := c.RunEnabled(context.Background(), name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", name, err, want)
		}
	}
	if len(runs) != 0 {
		t.Fatalf("sent %q", runs)
	}
	if err := c.RunEnabled(context.Background(), "on\u202e"); err != nil || len(runs) != 1 || runs[0] != "/v1/outer/ingesters/on\u202e/run" {
		t.Errorf("sent %q, %v", runs, err)
	}
}

func TestErrorKind(t *testing.T) {
	status := http.StatusUnauthorized
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) })
	_, err := c.Board(context.Background())
	if ErrorKind(err) != "auth" {
		t.Errorf("401 is %q", ErrorKind(err))
	}
	status = http.StatusInternalServerError
	if _, err = c.Board(context.Background()); ErrorKind(err) != "other" {
		t.Errorf("500 is %q", ErrorKind(err))
	}
	c.base.Host = "127.0.0.1:1"
	if _, err = c.Board(context.Background()); ErrorKind(err) != "unreachable" {
		t.Errorf("a closed port is %q", ErrorKind(err))
	}
}

func TestProjectClientRequests(t *testing.T) {
	var calls []string
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		calls = append(calls, strings.Join([]string{r.Method, r.URL.Path, r.Header.Get("Content-Type"), strings.TrimSpace(string(body))}, "|"))
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/outer/projects":
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"id":"proj_1","name":"Bill\u001b[31ming","description":"Line1\nLine2","mode":"inherit"}`)
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/outer/projects/proj_1":
			io.WriteString(w, `{"id":"proj_1","name":"Billing","description":"Updated","mode":"freeze"}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/outer/projects/proj_1":
			io.WriteString(w, `{"ok":true}`)
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/outer/cards/sig_1/project":
			io.WriteString(w, `{"ok":true}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/repopulate"):
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, `{"ok":true}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	ctx := context.Background()
	p, err := c.CreateProject(ctx, "Billing", "Line1\nLine2", domain.ProjectModeInherit)
	if err != nil || p.ID != "proj_1" || p.Name != "Billing" || p.Description != "Line1\nLine2" {
		t.Fatalf("CreateProject: %+v %v", p, err)
	}
	mode := domain.ProjectModeFreeze
	updated, err := c.UpdateProject(ctx, "proj_1", nil, nil, &mode)
	if err != nil || updated.Mode != domain.ProjectModeFreeze {
		t.Fatalf("UpdateProject: %+v %v", updated, err)
	}
	if err := c.AssignCardProject(ctx, "sig_1", "proj_1"); err != nil {
		t.Fatalf("AssignCardProject: %v", err)
	}
	if err := c.Repopulate(ctx, "proj_1"); err != nil {
		t.Fatalf("Repopulate(proj_1): %v", err)
	}
	if err := c.Repopulate(ctx, ""); err != nil {
		t.Fatalf("Repopulate(all): %v", err)
	}
	if err := c.DeleteProject(ctx, "proj_1"); err != nil {
		t.Fatalf("DeleteProject: %v", err)
	}
	if len(calls) != 6 {
		t.Fatalf("calls = %v", calls)
	}
	if !strings.HasPrefix(calls[0], "POST|/v1/outer/projects|application/json|") {
		t.Errorf("call[0] = %q", calls[0])
	}
	if !strings.HasPrefix(calls[1], "PATCH|/v1/outer/projects/proj_1|application/json|") {
		t.Errorf("call[1] = %q", calls[1])
	}
	if !strings.HasPrefix(calls[2], "PATCH|/v1/outer/cards/sig_1/project|application/json|") {
		t.Errorf("call[2] = %q", calls[2])
	}
	if !strings.HasPrefix(calls[3], "POST|/v1/outer/projects/proj_1/repopulate|application/json|") {
		t.Errorf("call[3] = %q", calls[3])
	}
	if !strings.HasPrefix(calls[4], "POST|/v1/outer/repopulate|application/json|") {
		t.Errorf("call[4] = %q", calls[4])
	}
	if calls[5] != "DELETE|/v1/outer/projects/proj_1||" {
		t.Errorf("call[5] = %q", calls[5])
	}
}
