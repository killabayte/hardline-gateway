package bitbucket_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/killabayte/hardline-gateway/internal/bitbucket"
	"github.com/killabayte/hardline-gateway/internal/bitbucket/bitbuckettest"
	"github.com/killabayte/hardline-gateway/internal/credential"
)

const (
	marker = "ATATT3xHARDLINE-MARKER-kV7qZ2mN8pL4wX9c_Rt5.Yb~Hs+Jd/Ef=="
	remote = "REMOTE-TEXT-that-the-forge-sent"
	actor  = "{11111111-2222-3333-4444-55555555abcd}"
	repoID = "{aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee}"
	name   = "workspace/disposable-repo"
	origin = "api.bitbucket.org:443"
)

// The environment of every test in this package names a proxy. A request
// that went by the environment would connect to it, and the record of the
// connections would show that.
func TestMain(m *testing.M) {
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		os.Setenv(name, "http://127.0.0.1:9")
	}
	os.Unsetenv("NO_PROXY")
	os.Unsetenv("no_proxy")
	os.Exit(m.Run())
}

func token(t testing.TB) credential.Secret {
	t.Helper()
	secret, err := credential.Parse(marker)
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

// serve starts a stand-in for the forge and returns a client that reaches
// it in place of the real network.
func serve(t *testing.T, handler http.HandlerFunc) (*bitbuckettest.Fixture, *bitbucket.Client) {
	t.Helper()
	fixture := bitbuckettest.Start(t, "api.bitbucket.org", handler)
	return fixture, bitbucket.New(token(t), "test", fixture.Network)
}

func answer(status int, contentType, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		w.WriteHeader(status)
		io.WriteString(w, body)
	}
}

func user(uuid string) string {
	return `{"type": "user", "uuid": "` + uuid + `", "display_name": "` + remote + `", "links": {"self": {"href": "https://elsewhere.example/` + remote + `"}}, "account_id": "1"}`
}

func repository(uuid, fullName string) string {
	return `{"type": "repository", "uuid": "` + uuid + `", "full_name": "` + fullName + `", "description": "` + remote + `", "is_private": true, "workspace": {"type": "workspace", "uuid": "{00000000-0000-0000-0000-000000000000}"}}`
}

// kind returns the class of a failure of the client, and checks that its
// text holds neither the token nor anything the forge sent.
func kind(t *testing.T, err error) bitbucket.Kind {
	t.Helper()
	var be *bitbucket.Error
	if !errors.As(err, &be) {
		t.Fatalf("the error is %#v, want a *bitbucket.Error", err)
	}
	for _, text := range []string{err.Error(), fmt.Sprintf("%v %+v %#v %q", err, err, err, err)} {
		if strings.Contains(text, marker) || strings.Contains(text, marker[:10]) || strings.Contains(text, "REMOTE") || strings.Contains(text, "elsewhere") {
			t.Errorf("the error says what it must not: %s", text)
		}
	}
	return be.Kind
}

// onlyOrigin checks that every connection was meant for the origin, and how
// many requests arrived.
func onlyOrigin(t *testing.T, f *bitbuckettest.Fixture, requests int) {
	t.Helper()
	for _, address := range f.Dials() {
		if address != origin {
			t.Errorf("a connection was opened to %s", address)
		}
	}
	if got := len(f.Requests()); got != requests {
		t.Errorf("%d requests arrived, want %d", got, requests)
	}
	for _, r := range f.Requests() {
		if r.Method != "GET" || r.Host != "api.bitbucket.org" || r.ServerName != "api.bitbucket.org" {
			t.Errorf("a request arrived as %s for %s (TLS name %s)", r.Method, r.Host, r.ServerName)
		}
	}
}

func TestTheTwoRequests(t *testing.T) {
	fixture, client := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		switch r.URL.Path {
		case "/2.0/user":
			io.WriteString(w, user(strings.ToUpper(actor)))
		case "/2.0/repositories/Workspace/Disposable-Repo":
			io.WriteString(w, " \n"+repository(strings.ToUpper(repoID), "workspace/DISPOSABLE-repo")+"\n ")
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	if got, err := client.Viewer(ctx); err != nil || got != actor {
		t.Fatalf("Viewer = %q, %v; want %q", got, err, actor)
	}
	if got, err := client.Repository(ctx, "Workspace/Disposable-Repo"); err != nil || got != repoID {
		t.Fatalf("Repository = %q, %v; want %q", got, err, repoID)
	}

	requests := fixture.Requests()
	if len(requests) != 2 {
		t.Fatalf("%d requests arrived, want 2", len(requests))
	}
	for i, uri := range []string{"/2.0/user", "/2.0/repositories/Workspace/Disposable-Repo"} {
		r := requests[i]
		if r.Method != "GET" || r.Host != "api.bitbucket.org" || r.ServerName != "api.bitbucket.org" || r.URI != uri {
			t.Errorf("request %d = %s %s to %s (TLS name %s), want GET %s to api.bitbucket.org", i+1, r.Method, r.URI, r.Host, r.ServerName, uri)
		}
		if r.Authorization != "Bearer "+marker {
			t.Errorf("request %d does not carry the token as a Bearer token", i+1)
		}
		if r.Header.Get("Accept") != "application/json" || r.Header.Get("User-Agent") != "hardline/test" {
			t.Errorf("request %d has Accept %q and User-Agent %q", i+1, r.Header.Get("Accept"), r.Header.Get("User-Agent"))
		}
		for _, absent := range []string{"Cookie", "Content-Length", "Content-Type", "Referer", "Proxy-Authorization"} {
			if r.Header.Get(absent) != "" {
				t.Errorf("request %d has the header %s", i+1, absent)
			}
		}
	}
	if dials := fixture.Dials(); !slices.Equal(dials, []string{origin, origin}) {
		t.Errorf("the connections went to %v, want twice %s", dials, origin)
	}
}

// A name that is not WORKSPACE/NAME in plain signs never becomes a request.
func TestForbiddenDestinations(t *testing.T) {
	fixture, client := serve(t, answer(200, "application/json", repository(repoID, name)))
	for _, bad := range []string{
		"", "/", "workspace", "workspace/", "/name", "workspace/name/", "workspace//name", "a/b/c",
		"..", "../name", "workspace/..", "./name", "workspace/.", "workspace/../../user",
		"work space/name", "workspace/na me", " workspace/name", "workspace/name ", "workspace/name\n", "workspace/na\tme",
		"workspace/name?fields=uuid", "workspace/name#fragment", "workspace/name;v=1", "workspace/name&x",
		"work%2Fspace/name", "workspace/na%2fme", "workspace/%2e%2e", "workspace/name%00", "workspace/name%20",
		"user@workspace/name", "user:secret@workspace/name", "workspace:8443/name",
		"{workspace}/name", "workspace/" + repoID, "{}/" + repoID,
		"wörkspace/name", "workspace/näme", `workspace\name`, `workspace/na"me`, "workspace/na'me", "workspace/*", "workspace/~name",
		"workspace/" + strings.Repeat("a", 129), strings.Repeat("a", 129) + "/name",
		"https://evil.example/name", "//evil.example/name", "workspace/name\r\nHost: evil.example",
	} {
		id, err := client.Repository(context.Background(), bad)
		if id != "" || err == nil || kind(t, err) != bitbucket.Destination {
			t.Errorf("Repository(%q) = %q, %v; want a refusal of the destination", bad, id, err)
		}
	}
	if len(fixture.Requests()) != 0 || len(fixture.Dials()) != 0 {
		t.Errorf("%d requests were sent over %d connections, want none", len(fixture.Requests()), len(fixture.Dials()))
	}
}

// The last check before a request leaves knows two requests and no other.
func TestGuard(t *testing.T) {
	request := func(method, url string, change func(*http.Request)) *http.Request {
		req, err := http.NewRequest(method, url, nil)
		if err != nil {
			t.Fatalf("%s %s: %v", method, url, err)
		}
		if change != nil {
			change(req)
		}
		return req
	}
	for _, req := range []*http.Request{
		request("GET", bitbucket.Origin+"/2.0/user", nil),
		request("GET", bitbucket.Origin+"/2.0/repositories/workspace/name", nil),
		request("GET", bitbucket.Origin+"/2.0/repositories/Work.space_1/na-me.git", nil),
	} {
		if !bitbucket.Permitted(req) {
			t.Errorf("GET %s is refused", req.URL)
		}
	}

	fixture, client := serve(t, answer(200, "application/json", user(actor)))
	for name, req := range map[string]*http.Request{
		"POST":                  request("POST", bitbucket.Origin+"/2.0/user", nil),
		"PUT":                   request("PUT", bitbucket.Origin+"/2.0/repositories/workspace/name", nil),
		"DELETE":                request("DELETE", bitbucket.Origin+"/2.0/repositories/workspace/name", nil),
		"PATCH":                 request("PATCH", bitbucket.Origin+"/2.0/user", nil),
		"HEAD":                  request("HEAD", bitbucket.Origin+"/2.0/user", nil),
		"OPTIONS":               request("OPTIONS", bitbucket.Origin+"/2.0/user", nil),
		"get in lower case":     request("get", bitbucket.Origin+"/2.0/user", nil),
		"a body":                request("GET", bitbucket.Origin+"/2.0/user", func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader("{}")) }),
		"plain http":            request("GET", "http://api.bitbucket.org/2.0/user", nil),
		"another host":          request("GET", "https://evil.example/2.0/user", nil),
		"a host that ends so":   request("GET", "https://evil-api.bitbucket.org/2.0/user", nil),
		"a subdomain":           request("GET", "https://x.api.bitbucket.org/2.0/user", nil),
		"the web site":          request("GET", "https://bitbucket.org/2.0/user", nil),
		"a port":                request("GET", "https://api.bitbucket.org:8443/2.0/user", nil),
		"the default port":      request("GET", "https://api.bitbucket.org:443/2.0/user", nil),
		"a dot after the host":  request("GET", "https://api.bitbucket.org./2.0/user", nil),
		"the host in capitals":  request("GET", "https://API.BITBUCKET.ORG/2.0/user", nil),
		"user information":      request("GET", "https://user:secret@api.bitbucket.org/2.0/user", nil),
		"the origin as a user":  request("GET", "https://api.bitbucket.org@evil.example/2.0/user", nil),
		"another Host header":   request("GET", bitbucket.Origin+"/2.0/user", func(r *http.Request) { r.Host = "evil.example" }),
		"a query":               request("GET", bitbucket.Origin+"/2.0/user?fields=uuid", nil),
		"an empty query":        request("GET", bitbucket.Origin+"/2.0/user?", nil),
		"a fragment":            request("GET", bitbucket.Origin+"/2.0/user#x", nil),
		"the emails":            request("GET", bitbucket.Origin+"/2.0/user/emails", nil),
		"a slash at the end":    request("GET", bitbucket.Origin+"/2.0/user/", nil),
		"the workspaces":        request("GET", bitbucket.Origin+"/2.0/workspaces", nil),
		"all repositories":      request("GET", bitbucket.Origin+"/2.0/repositories", nil),
		"a workspace":           request("GET", bitbucket.Origin+"/2.0/repositories/workspace", nil),
		"the pull requests":     request("GET", bitbucket.Origin+"/2.0/repositories/workspace/name/pullrequests", nil),
		"a merge":               request("POST", bitbucket.Origin+"/2.0/repositories/workspace/name/pullrequests/1/merge", nil),
		"the source":            request("GET", bitbucket.Origin+"/2.0/repositories/workspace/name/src", nil),
		"a climb":               request("GET", bitbucket.Origin+"/2.0/repositories/workspace/..", nil),
		"a climb to the user":   request("GET", bitbucket.Origin+"/2.0/repositories/../user", nil),
		"a dot":                 request("GET", bitbucket.Origin+"/2.0/repositories/workspace/.", nil),
		"an escaped slash":      request("GET", bitbucket.Origin+"/2.0/repositories/workspace/na%2Fme", nil),
		"an escaped letter":     request("GET", bitbucket.Origin+"/2.0/%75ser", func(r *http.Request) { r.URL.RawPath = "/2.0/%75ser" }),
		"version 1":             request("GET", bitbucket.Origin+"/1.0/user", nil),
		"no path":               request("GET", bitbucket.Origin, nil),
		"the root":              request("GET", bitbucket.Origin+"/", nil),
		"two slashes":           request("GET", bitbucket.Origin+"//2.0/user", nil),
		"a line feed at an end": request("GET", bitbucket.Origin+"/2.0/user", func(r *http.Request) { r.URL.Path += "\n" }),
		"an opaque address":     request("GET", bitbucket.Origin+"/2.0/user", func(r *http.Request) { r.URL.Opaque = "//evil.example/2.0/user" }),
	} {
		if bitbucket.Permitted(req) {
			t.Errorf("%s: %s %s is permitted", name, req.Method, req.URL)
		}
		// The client's own transport refuses it, whoever built the request.
		req.Header.Set("Authorization", "Bearer "+marker)
		resp, err := bitbucket.Transport(client).RoundTrip(req)
		if err == nil {
			resp.Body.Close()
			t.Errorf("%s: the transport sent it", name)
		} else if kind(t, err) != bitbucket.Destination {
			t.Errorf("%s: the transport failed with %v, want a refusal of the destination", name, err)
		}
	}
	if len(fixture.Requests()) != 0 || len(fixture.Dials()) != 0 {
		t.Errorf("%d requests were sent over %d connections, want none", len(fixture.Requests()), len(fixture.Dials()))
	}
}

func TestNoProxyByConstruction(t *testing.T) {
	_, client := serve(t, answer(200, "application/json", user(actor)))
	if bitbucket.Inner(client).Proxy != nil {
		t.Error("the transport has a proxy function")
	}
	if os.Getenv("HTTPS_PROXY") == "" {
		t.Error("the tests of this package have to run with a proxy in the environment")
	}
	// The released client differs from the one under test in the network
	// alone: the real dialer and the system's authorities.
	released := bitbucket.Inner(bitbucket.New(token(t), "test", bitbucket.Network{}))
	if released.Proxy != nil || released.TLSClientConfig.RootCAs != nil || released.TLSClientConfig.InsecureSkipVerify {
		t.Errorf("the released transport = %+v", released)
	}
}

// A redirect is refused where it arrives. No second request is made, not to
// the place it names and not to the origin either.
func TestRedirectsAreNotFollowed(t *testing.T) {
	for _, status := range []int{300, 301, 302, 303, 307, 308} {
		for label, location := range map[string]string{
			"another host":             "https://evil.example/2.0/user",
			"plain http":               "http://api.bitbucket.org/2.0/user",
			"another path":             "https://api.bitbucket.org/2.0/user/emails",
			"the same request":         "https://api.bitbucket.org/2.0/user",
			"the other request":        "/2.0/repositories/workspace/disposable-repo",
			"a relative path":          "user",
			"a host without a scheme":  "//evil.example/2.0/user",
			"user information":         "https://api.bitbucket.org@evil.example/2.0/user",
			"not an address":           "http://[::1",
			"a broken escape":          "/2.0/%zz",
			"a script":                 "javascript:alert(1)",
			"a file":                   "file:///etc/passwd",
			"nothing":                  "",
			"the token and other text": "https://evil.example/?token=" + marker + "&" + remote,
		} {
			t.Run(fmt.Sprintf("%d to %s", status, label), func(t *testing.T) {
				fixture, client := serve(t, func(w http.ResponseWriter, r *http.Request) {
					if location != "" {
						w.Header()["Location"] = []string{location}
					}
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(status)
					io.WriteString(w, user(actor))
				})
				id, err := client.Viewer(context.Background())
				if id != "" || err == nil || kind(t, err) != bitbucket.Redirected {
					t.Errorf("Viewer = %q, %v; want a refusal of the redirect", id, err)
				}
				id, err = client.Repository(context.Background(), name)
				if id != "" || err == nil || kind(t, err) != bitbucket.Redirected {
					t.Errorf("Repository = %q, %v; want a refusal of the redirect", id, err)
				}
				onlyOrigin(t, fixture, 2)
				if dials := fixture.Dials(); len(dials) != 2 {
					t.Errorf("the connections went to %v, want two to the origin", dials)
				}
			})
		}
	}
}

func TestStatuses(t *testing.T) {
	hostile := `{"type": "error", "error": {"message": "` + remote + ` ` + marker + `"}}`
	for status, want := range map[int]bitbucket.Kind{
		400: bitbucket.Status,
		401: bitbucket.Unauthorized,
		403: bitbucket.Forbidden,
		404: bitbucket.NotFound,
		405: bitbucket.Status,
		410: bitbucket.Status,
		418: bitbucket.Status,
		429: bitbucket.RateLimited,
		500: bitbucket.Status,
		502: bitbucket.Status,
		503: bitbucket.Status,
		// A success that is not 200 is no answer to these requests.
		201: bitbucket.Status,
		202: bitbucket.Status,
		203: bitbucket.Status,
		206: bitbucket.Status,
		299: bitbucket.Status,
		304: bitbucket.Redirected,
	} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			body := hostile
			if status < 300 {
				body = user(actor) // a complete and valid object, with the wrong status
			}
			if status == 304 {
				body = ""
			}
			fixture, client := serve(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("WWW-Authenticate", `Bearer realm="`+remote+`"`)
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(status)
				io.WriteString(w, body)
			})
			id, err := client.Viewer(context.Background())
			if id != "" || err == nil {
				t.Fatalf("Viewer = %q, %v; want a failure", id, err)
			}
			if got := kind(t, err); got != want {
				t.Errorf("the failure is of class %d, want %d: %v", got, want, err)
			}
			var be *bitbucket.Error
			if errors.As(err, &be); be.Status != status || !strings.Contains(err.Error(), fmt.Sprint(status)) {
				t.Errorf("the failure does not name the status %d: %v", status, err)
			}
			// No second try, whatever the status.
			onlyOrigin(t, fixture, 1)
		})
	}
	t.Run("204", func(t *testing.T) {
		fixture, client := serve(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
		if _, err := client.Viewer(context.Background()); err == nil || kind(t, err) != bitbucket.Status {
			t.Errorf("Viewer = %v, want a failure for the status", err)
		}
		onlyOrigin(t, fixture, 1)
	})
}

func TestAnswersThatAreAccepted(t *testing.T) {
	for name, tc := range map[string]struct{ contentType, body string }{
		"plain":                       {"application/json", user(actor)},
		"with a character set":        {"application/json; charset=utf-8", user(actor)},
		"the type in capitals":        {"Application/JSON;charset=UTF-8", user(actor)},
		"white space around":          {"application/json", "\n\t " + user(actor) + " \r\n"},
		"identity in capitals":        {"application/json", user(strings.ToUpper(actor))},
		"fields in another order":     {"application/json", `{"zzz": [1, {"uuid": "inner"}], "uuid": "` + actor + `", "type": "user"}`},
		"unknown fields of each kind": {"application/json", `{"type": "user", "uuid": "` + actor + `", "a": null, "b": true, "c": 1.5e3, "d": [], "e": {"type": "team", "uuid": "x"}, "UUID2": "` + remote + `"}`},
	} {
		t.Run(name, func(t *testing.T) {
			_, client := serve(t, answer(200, tc.contentType, tc.body))
			if id, err := client.Viewer(context.Background()); err != nil || id != actor {
				t.Errorf("Viewer = %q, %v; want %q", id, err, actor)
			}
		})
	}
}

func TestAnswersThatAreRefused(t *testing.T) {
	object := func(members string) string { return "{" + members + "}" }
	typ, id := `"type": "user"`, `"uuid": "`+actor+`"`
	for name, tc := range map[string]struct{ contentType, body string }{
		"no content type":            {"", user(actor)},
		"a page":                     {"text/html", user(actor)},
		"plain text":                 {"text/plain; charset=utf-8", user(actor)},
		"a longer type":              {"application/json-patch+json", user(actor)},
		"a type that starts so":      {"application/jsonx", user(actor)},
		"a broken type":              {"application/json; charset", user(actor)},
		"two types":                  {"application/json, text/html", user(actor)},
		"nothing":                    {"application/json", ""},
		"white space":                {"application/json", " \n "},
		"null":                       {"application/json", "null"},
		"a list":                     {"application/json", "[" + user(actor) + "]"},
		"a string":                   {"application/json", `"` + actor + `"`},
		"a number":                   {"application/json", "1"},
		"an empty object":            {"application/json", "{}"},
		"a second object":            {"application/json", user(actor) + user(actor)},
		"a second object on a line":  {"application/json", user(actor) + "\n" + user(strangerID)},
		"words after the object":     {"application/json", user(actor) + " trailing"},
		"a comma after the object":   {"application/json", user(actor) + ","},
		"a truncated object":         {"application/json", user(actor)[:40]},
		"not JSON":                   {"application/json", "<html>" + remote + "</html>"},
		"a comment":                  {"application/json", "// note\n" + user(actor)},
		"no identity":                {"application/json", object(typ)},
		"a null identity":            {"application/json", object(typ + `, "uuid": null`)},
		"a number as identity":       {"application/json", object(typ + `, "uuid": 7`)},
		"an object as identity":      {"application/json", object(typ + `, "uuid": {"uuid": "` + actor + `"}`)},
		"an empty identity":          {"application/json", object(typ + `, "uuid": ""`)},
		"an identity without braces": {"application/json", object(typ + `, "uuid": "11111111-2222-3333-4444-555555555555"`)},
		"an identity with more":      {"application/json", object(typ + `, "uuid": "` + actor + ` "`)},
		"an identity that is a name": {"application/json", object(typ + `, "uuid": "` + remote + `"`)},
		"the identity in capitals":   {"application/json", object(typ + `, "UUID": "` + actor + `"`)},
		"the identity as Uuid":       {"application/json", object(typ + `, "Uuid": "` + actor + `"`)},
		"the identity one level in":  {"application/json", object(typ + `, "user": {"uuid": "` + actor + `"}`)},
		"the identity twice":         {"application/json", object(typ + ", " + id + ", " + id)},
		"two identities":             {"application/json", object(typ + ", " + id + `, "uuid": "` + strangerID + `"`)},
		"two identities, null first": {"application/json", object(typ + `, "uuid": null, ` + id)},
		"no type":                    {"application/json", object(id)},
		"a null type":                {"application/json", object(id + `, "type": null`)},
		"the type of a team":         {"application/json", object(id + `, "type": "team"`)},
		"the type of a repository":   {"application/json", object(id + `, "type": "repository"`)},
		"the type of an error":       {"application/json", object(id + `, "type": "error"`)},
		"the type in capitals":       {"application/json", object(id + `, "Type": "user"`)},
		"the type twice":             {"application/json", object(typ + ", " + typ + ", " + id)},
		"a repeated unknown field":   {"application/json", object(typ + ", " + id + `, "x": 1, "x": 2`)},
		"text that is not UTF-8":     {"application/json", object(typ + ", " + id + `, "x": "` + "\xff\xfe" + `"`)},
	} {
		t.Run(name, func(t *testing.T) {
			fixture, client := serve(t, answer(200, tc.contentType, tc.body))
			id, err := client.Viewer(context.Background())
			if id != "" || err == nil || kind(t, err) != bitbucket.Malformed {
				t.Errorf("Viewer = %q, %v; want a refusal of the answer", id, err)
			}
			onlyOrigin(t, fixture, 1)
		})
	}
}

const strangerID = "{99999999-8888-7777-6666-555555555555}"

// The answer has to be about the repository that was asked for.
func TestRepositoryAnswers(t *testing.T) {
	for label, tc := range map[string]struct {
		body string
		ok   bool
	}{
		"the repository":           {repository(repoID, name), true},
		"its name in another case": {repository(repoID, "WorkSpace/Disposable-REPO"), true},
		"another repository":       {repository(repoID, "workspace/other"), false},
		// Signs that are no letters of a repository name, and that a
		// comparison without regard to case takes for s and k.
		"a long s in the workspace":   {repository(repoID, "work\u017fpace/disposable-repo"), false},
		"a long s in the name":        {repository(repoID, "workspace/di\u017fposable-repo"), false},
		"a Kelvin sign":               {repository(repoID, "wor\u212aspace/disposable-repo"), false},
		"a Kelvin sign, written out":  {repository(repoID, `wor\u212aspace/disposable-repo`), false},
		"a dotless i":                 {repository(repoID, "workspace/d\u0131sposable-repo"), false},
		"a wide letter":               {repository(repoID, "\uff57orkspace/disposable-repo"), false},
		"a space at the end":          {repository(repoID, name+" "), false},
		"a second slash":              {repository(repoID, name+"/"), false},
		"a workspace of two dots":     {repository(repoID, "../disposable-repo"), false},
		"another workspace":           {repository(repoID, "elsewhere/disposable-repo"), false},
		"a longer name":               {repository(repoID, name+"-2"), false},
		"no name":                     {`{"type": "repository", "uuid": "` + repoID + `"}`, false},
		"a null name":                 {`{"type": "repository", "uuid": "` + repoID + `", "full_name": null}`, false},
		"the name as Full_Name":       {`{"type": "repository", "uuid": "` + repoID + `", "Full_Name": "` + name + `"}`, false},
		"the name twice":              {`{"type": "repository", "uuid": "` + repoID + `", "full_name": "` + name + `", "full_name": "` + name + `"}`, false},
		"a user":                      {user(repoID), false},
		"the type of a user":          {`{"type": "user", "uuid": "` + repoID + `", "full_name": "` + name + `"}`, false},
		"no identity":                 {`{"type": "repository", "full_name": "` + name + `"}`, false},
		"the identity of a workspace": {`{"type": "repository", "full_name": "` + name + `", "workspace": {"uuid": "` + repoID + `"}}`, false},
	} {
		t.Run(label, func(t *testing.T) {
			fixture, client := serve(t, answer(200, "application/json", tc.body))
			id, err := client.Repository(context.Background(), name)
			switch {
			case tc.ok && (err != nil || id != repoID):
				t.Errorf("Repository = %q, %v; want %q", id, err, repoID)
			case !tc.ok && (id != "" || err == nil || kind(t, err) != bitbucket.Malformed):
				t.Errorf("Repository = %q, %v; want a refusal of the answer", id, err)
			}
			onlyOrigin(t, fixture, 1)
		})
	}
}

func TestAnswersThatAreTooLargeOrTooSlow(t *testing.T) {
	t.Run("at the limit", func(t *testing.T) {
		body := user(actor)
		body += strings.Repeat(" ", bitbucket.BodyLimit-len(body))
		_, client := serve(t, answer(200, "application/json", body))
		if id, err := client.Viewer(context.Background()); err != nil || id != actor {
			t.Errorf("Viewer = %q, %v", id, err)
		}
	})
	t.Run("one byte over the limit", func(t *testing.T) {
		body := user(actor)
		body += strings.Repeat(" ", bitbucket.BodyLimit-len(body)+1)
		_, client := serve(t, answer(200, "application/json", body))
		if _, err := client.Viewer(context.Background()); err == nil || kind(t, err) != bitbucket.TooLarge {
			t.Errorf("Viewer = %v, want a refusal for the size", err)
		}
	})
	t.Run("without end", func(t *testing.T) {
		_, client := serve(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"type": "user", "uuid": "`+actor+`", "x": "`)
			chunk := strings.Repeat("a", 64<<10)
			for r.Context().Err() == nil {
				if _, err := io.WriteString(w, chunk); err != nil {
					return
				}
			}
		})
		started := time.Now()
		if _, err := client.Viewer(context.Background()); err == nil || kind(t, err) != bitbucket.TooLarge {
			t.Errorf("Viewer = %v, want a refusal for the size", err)
		}
		if took := time.Since(started); took > 10*time.Second {
			t.Errorf("it took %v to give up", took)
		}
	})

	slow := func(t *testing.T, handler http.HandlerFunc) {
		bitbucket.SetRequestTimeout(t, 300*time.Millisecond)
		fixture, client := serve(t, handler)
		started := time.Now()
		if _, err := client.Viewer(context.Background()); err == nil || kind(t, err) != bitbucket.Timeout {
			t.Errorf("Viewer = %v, want a timeout", err)
		}
		if took := time.Since(started); took > 5*time.Second {
			t.Errorf("it took %v to give up", took)
		}
		onlyOrigin(t, fixture, 1)
	}
	t.Run("no answer", func(t *testing.T) {
		slow(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	})
	t.Run("an answer that stops in the middle", func(t *testing.T) {
		slow(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"type": "user", `)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		})
	})
	t.Run("an answer that trickles", func(t *testing.T) {
		slow(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			for r.Context().Err() == nil {
				io.WriteString(w, " ")
				w.(http.Flusher).Flush()
				time.Sleep(20 * time.Millisecond)
			}
		})
	})
	t.Run("interrupted", func(t *testing.T) {
		fixture, client := serve(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(100*time.Millisecond, cancel)
		if _, err := client.Viewer(ctx); err == nil || kind(t, err) != bitbucket.Interrupted {
			t.Errorf("Viewer = %v, want an interruption", err)
		}
		onlyOrigin(t, fixture, 1)
	})
}

// The token goes to a server that proves to be the origin, and to no other.
func TestTheConnectionIsVerified(t *testing.T) {
	t.Run("an authority that is not trusted", func(t *testing.T) {
		fixture := bitbuckettest.Start(t, "api.bitbucket.org", answer(200, "application/json", user(actor)))
		client := bitbucket.New(token(t), "test", fixture.Untrusted(t))
		if _, err := client.Viewer(context.Background()); err == nil || kind(t, err) != bitbucket.Untrusted {
			t.Errorf("Viewer = %v, want a refusal of the certificate", err)
		}
		onlyOrigin(t, fixture, 0)
	})
	for _, other := range []string{"evil.example", "bitbucket.org", "api.bitbucket.org.evil.example", "xapi.bitbucket.org", "*.org"} {
		t.Run("a certificate for "+other, func(t *testing.T) {
			fixture := bitbuckettest.Start(t, other, answer(200, "application/json", user(actor)))
			client := bitbucket.New(token(t), "test", fixture.Network)
			if _, err := client.Viewer(context.Background()); err == nil || kind(t, err) != bitbucket.Untrusted {
				t.Errorf("Viewer = %v, want a refusal of the certificate", err)
			}
			onlyOrigin(t, fixture, 0)
		})
	}
	t.Run("a server without TLS", func(t *testing.T) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		var mu sync.Mutex
		var received []byte
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				go func() {
					defer conn.Close()
					conn.SetDeadline(time.Now().Add(2 * time.Second))
					buf := make([]byte, 4096)
					n, _ := conn.Read(buf)
					mu.Lock()
					received = append(received, buf[:n]...)
					mu.Unlock()
					io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 2\r\n\r\n{}")
				}()
			}
		}()
		client := bitbucket.New(token(t), "test", bitbucket.Network{Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, listener.Addr().String())
		}})
		// The answer in plain HTTP is never read as an answer.
		if id, err := client.Viewer(context.Background()); id != "" || err == nil || (kind(t, err) != bitbucket.Untrusted && kind(t, err) != bitbucket.Connection) {
			t.Errorf("Viewer = %q, %v; want a refusal of the connection", id, err)
		}
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(string(received), marker) || strings.Contains(string(received), "Authorization") {
			t.Error("the token was sent over a connection that is not secure")
		}
	})
}

func TestNetworkFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want bitbucket.Kind
	}{
		"the name is not found":     {&net.DNSError{Err: "no such host " + remote, Name: "api.bitbucket.org", IsNotFound: true}, bitbucket.NameResolution},
		"the connection is refused": {&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}, bitbucket.Connection},
		"the network is down":       {errors.New("network is unreachable " + remote + " " + marker), bitbucket.Connection},
		"the dialer times out":      {&net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}, bitbucket.Timeout},
	} {
		t.Run(name, func(t *testing.T) {
			var wanted []string
			client := bitbucket.New(token(t), "test", bitbucket.Network{Dial: func(_ context.Context, _, address string) (net.Conn, error) {
				wanted = append(wanted, address)
				return nil, tc.err
			}})
			_, err := client.Viewer(context.Background())
			if err == nil || kind(t, err) != tc.want {
				t.Errorf("Viewer = %v, want class %d", err, tc.want)
			}
			if !slices.Equal(wanted, []string{origin}) {
				t.Errorf("the connections went to %v, want one to %s", wanted, origin)
			}
		})
	}
}

// lateClose is a connection that is closed a while after it was told so. A
// loaded machine does the same between the two steps in which a TLS
// connection is closed: the server hears of the end and can still answer it.
type lateClose struct{ net.Conn }

func (c lateClose) Close() error {
	time.Sleep(200 * time.Millisecond)
	return c.Conn.Close()
}

// A request whose context has ended failed of that, also where the server
// ends its answer in good order once the client hangs up, and that end
// still arrives: what was read is then not an answer in time.
func TestAnAnswerThatEndsInGoodOrderAfterTheRequestEnded(t *testing.T) {
	part := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"type": "user", `)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}
	for name, tc := range map[string]struct {
		handler http.HandlerFunc
		gaveUp  bool
		want    bitbucket.Kind
	}{
		"no answer, then an empty one, after the limit":                {func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, false, bitbucket.Timeout},
		"a part of an answer, then its end, after the limit":           {part, false, bitbucket.Timeout},
		"a part of an answer, then its end, for a caller that gave up": {part, true, bitbucket.Interrupted},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			if tc.gaveUp {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				time.AfterFunc(300*time.Millisecond, cancel)
			} else {
				bitbucket.SetRequestTimeout(t, 300*time.Millisecond)
			}
			fixture := bitbuckettest.Start(t, "api.bitbucket.org", tc.handler)
			network := fixture.Network
			dial := network.Dial
			network.Dial = func(ctx context.Context, kind, address string) (net.Conn, error) {
				conn, err := dial(ctx, kind, address)
				if err != nil {
					return nil, err
				}
				return lateClose{conn}, nil
			}
			client := bitbucket.New(token(t), "test", network)
			if _, err := client.Viewer(ctx); err == nil || kind(t, err) != tc.want {
				t.Fatalf("Viewer = %v, want the failure of kind %d", err, tc.want)
			}
		})
	}
}
