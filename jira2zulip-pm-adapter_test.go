package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestExtractMentionedUsers(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"привет ~ivan посмотри", []string{"ivan"}},
		{"[~ivan.petrov] глянь", []string{"ivan.petrov"}},
		{"~ivan.petrov, глянь", []string{"ivan.petrov"}},
		{"спасибо ~ivan.", []string{"ivan"}},
		{"[~a] и [~b] и ещё раз [~A]", []string{"a", "b"}},
		{"~user@corp.tld ок", []string{"user@corp.tld"}},
		{"около ~100 штук", nil},
		{"без упоминаний", nil},
	}
	for _, c := range cases {
		if got := extractMentionedUsers(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("extractMentionedUsers(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestExtractIssueID(t *testing.T) {
	id, err := extractIssueID("https://jira.example/rest/api/2/issue/12345/comment/777")
	if err != nil || id != "12345" {
		t.Fatalf("got %q, %v", id, err)
	}
	if _, err := extractIssueID("https://jira.example/nothing"); err == nil {
		t.Fatal("expected error")
	}
}

type zulipMock struct {
	mu    sync.Mutex
	forms []url.Values
	auth  [2]string
	srv   *httptest.Server
}

func newZulipMock(status int) *zulipMock {
	m := &zulipMock{}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		m.mu.Lock()
		m.forms = append(m.forms, r.PostForm)
		m.auth[0], m.auth[1], _ = r.BasicAuth()
		m.mu.Unlock()
		w.WriteHeader(status)
		w.Write([]byte(`{"result":"x"}`))
	}))
	return m
}

func testApp(zulipURL string) *app {
	return &app{
		cfg: config{
			ZulipAPIURL:      zulipURL,
			ZulipBotEmail:    "bot@chat",
			ZulipAPIKey:      "key",
			ZulipEmailDomain: "ad.example",
			JiraURL:          "https://jira.example",
		},
		client: http.DefaultClient,
	}
}

func TestSendToZulipEncodesContent(t *testing.T) {
	z := newZulipMock(200)
	defer z.srv.Close()
	a := testApp(z.srv.URL)

	content := "a&b=c+d %41\n\nвторая строка"
	if err := a.sendToZulip("ivan.petrov", content); err != nil {
		t.Fatal(err)
	}
	if len(z.forms) != 1 {
		t.Fatalf("got %d requests", len(z.forms))
	}
	f := z.forms[0]
	if f.Get("content") != content {
		t.Errorf("content = %q, want %q", f.Get("content"), content)
	}
	if f.Get("to") != "ivan.petrov@ad.example" || f.Get("type") != "private" {
		t.Errorf("unexpected form: %v", f)
	}
	if z.auth != [2]string{"bot@chat", "key"} {
		t.Errorf("unexpected basic auth: %v", z.auth)
	}
}

func TestSendToZulipError(t *testing.T) {
	z := newZulipMock(400)
	defer z.srv.Close()
	if err := testApp(z.srv.URL).sendToZulip("x", "y"); err == nil {
		t.Fatal("expected error on 400")
	}
}

const payload = `{
  "issue": {"key": "PROJ-42"},
  "comment": {
    "self": "https://jira.example/rest/api/2/issue/1/comment/2",
    "body": "[~ivan.petrov] и ~maria, посмотрите; [~author] я сам. a&b",
    "author": {"name": "author"}
  }
}`

func post(a *app, target, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	a.handleWebhook(rec, httptest.NewRequest(http.MethodPost, target, strings.NewReader(body)))
	return rec
}

func TestWebhookNotifiesEachMentionedUserExceptAuthor(t *testing.T) {
	z := newZulipMock(200)
	defer z.srv.Close()
	rec := post(testApp(z.srv.URL), "/api", payload)
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if len(z.forms) != 2 {
		t.Fatalf("got %d messages, want 2", len(z.forms))
	}
	if z.forms[0].Get("to") != "ivan.petrov@ad.example" || z.forms[1].Get("to") != "maria@ad.example" {
		t.Errorf("unexpected recipients: %v %v", z.forms[0].Get("to"), z.forms[1].Get("to"))
	}
	c := z.forms[0].Get("content")
	if !strings.Contains(c, "[PROJ-42](https://jira.example/browse/PROJ-42)") || !strings.Contains(c, "a&b") {
		t.Errorf("unexpected content: %q", c)
	}
}

func TestWebhookAllFailedIsBadGateway(t *testing.T) {
	z := newZulipMock(400)
	defer z.srv.Close()
	if rec := post(testApp(z.srv.URL), "/api", payload); rec.Code != http.StatusBadGateway {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
}

func TestWebhookSecret(t *testing.T) {
	z := newZulipMock(200)
	defer z.srv.Close()
	a := testApp(z.srv.URL)
	a.cfg.WebhookSecret = "s3cret"

	if rec := post(a, "/api", payload); rec.Code != http.StatusUnauthorized {
		t.Errorf("no token: status %d", rec.Code)
	}
	if rec := post(a, "/api?token=wrong", payload); rec.Code != http.StatusUnauthorized {
		t.Errorf("wrong token: status %d", rec.Code)
	}
	if rec := post(a, "/api?token=s3cret", payload); rec.Code != 200 {
		t.Errorf("right token: status %d: %s", rec.Code, rec.Body)
	}
	if len(z.forms) != 2 {
		t.Errorf("got %d messages, want 2 (only authorized request sends)", len(z.forms))
	}
}

func TestWebhookBadInput(t *testing.T) {
	a := testApp("http://127.0.0.1:1")
	for name, body := range map[string]string{
		"not json":   `{`,
		"no comment": `{}`,
		"no mention": `{"issue":{"key":"P-1"},"comment":{"body":"hi","author":{"name":"a"}}}`,
		"no author":  `{"issue":{"key":"P-1"},"comment":{"body":"~x"}}`,
	} {
		if rec := post(a, "/api", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d", name, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	a.handleWebhook(rec, httptest.NewRequest(http.MethodGet, "/api", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: status %d", rec.Code)
	}
}

func TestWebhookFetchesIssueKeyWhenMissing(t *testing.T) {
	z := newZulipMock(200)
	defer z.srv.Close()
	jira := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/api/2/issue/1" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"key":"PROJ-7"}`))
	}))
	defer jira.Close()

	a := testApp(z.srv.URL)
	a.cfg.JiraURL = jira.URL
	a.cfg.JiraUsername, a.cfg.JiraPassword = "u", "p"
	body := `{"comment":{"self":"https://j/rest/api/2/issue/1/comment/2","body":"~ivan","author":{"name":"a"}}}`
	if rec := post(a, "/api", body); rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if c := z.forms[0].Get("content"); !strings.Contains(c, "PROJ-7") {
		t.Errorf("content missing fetched key: %q", c)
	}
}
