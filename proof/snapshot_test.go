// Package proof exercises a deliberately small, synthetic slice of the proposed API.
// There is no listener, arbitrary URL input or configurable repository.
package proof

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

const (
	route    = "/v1/repos/demo/pulls/7/snapshot"
	upstream = "https://forge.invalid/2.0/repositories/lab/demo/pullrequests/7"
	next     = upstream + "/comments?cursor=opaque"
)

type comment struct {
	ID   int    `json:"id"`
	Text string `json:"text"`
}

type manifest struct {
	Profile         string    `json:"profile"`
	Repo            string    `json:"repo"`
	Pull            int       `json:"pull"`
	Title           string    `json:"title"`
	Base            string    `json:"base_tip"`
	Head            string    `json:"head"`
	Merge           string    `json:"merge_base"`
	Files           []string  `json:"files"`
	Comments        []comment `json:"comments"`
	CommentCoverage string    `json:"comment_coverage"`
	Omissions       []string  `json:"omissions"`
}

type snapshot struct {
	ReviewID string   `json:"review_id"`
	Manifest manifest `json:"manifest"`
}

type gitFunc func(...string) string

func fixture(t *testing.T) (gitFunc, string, string, string) {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
			"GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=test@example.invalid",
			"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=test@example.invalid",
			"GIT_AUTHOR_DATE=2025-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2025-01-01T00:00:00Z",
		}
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v failed: %v", args, err)
		}
		return strings.TrimSuffix(string(out), "\n")
	}
	commit := func(name string) string {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("example\n"), 0600); err != nil {
			t.Fatal(err)
		}
		git("add", "--", name)
		git("commit", "-qm", name)
		return git("rev-parse", "HEAD")
	}
	git("init", "-q", "--template=", "--object-format=sha1", "-b", "main")
	fork := commit("common.txt")
	base := commit("target-only.txt")
	git("switch", "-qc", "feature", fork)
	head := commit("feature.txt")
	return git, fork, base, head
}

// In-memory HTTP transport. Neither handler can initiate network requests.
func get(h http.Handler, uri string, dst any) int {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, uri, nil))
	if w.Code == 200 && json.Unmarshal(w.Body.Bytes(), dst) != nil {
		return 502
	}
	return w.Code
}

type endpoint struct{ Commit struct{ Hash string } }
type pull struct {
	Title               string
	Source, Destination endpoint
}
type page struct {
	Values []comment
	Next   string
}

var full = regexp.MustCompile("^[0-9a-f]{40}$")

// The profile fixes one synthetic principal, repository, policy, diff mode and schema.
func gateway(git gitFunc, forge http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(405)
			return
		}
		if r.URL.RequestURI() != route {
			w.WriteHeader(404)
			return
		}
		var before, after pull
		if get(forge, upstream, &before) != 200 {
			w.WriteHeader(502)
			return
		}
		base, head := before.Destination.Commit.Hash, before.Source.Commit.Hash
		if !full.MatchString(base) || !full.MatchString(head) {
			w.WriteHeader(422)
			return
		}
		fork := git("merge-base", "--all", base, head)
		if !full.MatchString(fork) {
			w.WriteHeader(422)
			return
		}
		names := git("diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--name-only", "-z", fork, head, "--")
		m := manifest{Profile: "proof-v1", Repo: "fixture/demo", Pull: 7, Title: before.Title, Base: base, Head: head, Merge: fork,
			Files: []string{}, Comments: []comment{}, CommentCoverage: "traversed", Omissions: []string{}}
		if names != "" {
			m.Files = strings.Split(strings.TrimSuffix(names, "\x00"), "\x00")
		}
		for uri, n := upstream+"/comments", 0; uri != ""; n++ {
			var p page
			// Only the two fixture pages are allowed. A stale cursor or missing page is visible.
			if n >= 2 || (n == 1 && uri != next) || get(forge, uri, &p) != 200 || p.Values == nil {
				m.CommentCoverage = "partial"
				m.Omissions = append(m.Omissions, "comments_incomplete")
				break
			}
			m.Comments = append(m.Comments, p.Values...)
			uri = p.Next
		}
		if get(forge, upstream, &after) != 200 {
			w.WriteHeader(502)
			return
		}
		if before != after {
			w.WriteHeader(409)
			return
		}
		data, err := json.Marshal(m)
		if err != nil {
			w.WriteHeader(500)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(snapshot{fmt.Sprintf("sha256:%x", sha256.Sum256(data)), m})
	}
}

func TestSnapshot(t *testing.T) {
	git, fork, base, head := fixture(t)
	if base == fork || head == fork || base == head {
		t.Fatal("fixture must diverge")
	}
	run := func(mode string) (snapshot, int) {
		t.Helper()
		reads := 0
		forge := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" {
				t.Fatalf("unexpected method %s", r.Method)
			}
			switch r.URL.String() {
			case upstream:
				reads++
				h := head
				if mode == "moved" && reads > 1 {
					h = base
				}
				if mode == "short" {
					h = head[:12]
				}
				fmt.Fprintf(w, `{"title":"Add feature","source":{"commit":{"hash":%q}},"destination":{"commit":{"hash":%q}}}`, h, base)
			case upstream + "/comments":
				fmt.Fprintf(w, `{"values":[{"id":1,"text":"First"}],"next":%q}`, next)
			case next:
				if mode == "missing" {
					w.WriteHeader(503)
					return
				}
				text := "Second"
				if mode == "edit" {
					text = "Edited"
				}
				fmt.Fprintf(w, `{"values":[{"id":2,"text":%q}]}`, text)
			default:
				t.Fatalf("unexpected request %s", r.URL)
			}
		})
		var s snapshot
		code := get(gateway(git, forge), route, &s)
		return s, code
	}
	original, status := run("ok")
	m := original.Manifest
	if status != 200 || m.Merge != fork || m.Base != base || m.Head != head ||
		!reflect.DeepEqual(m.Files, []string{"feature.txt"}) ||
		!reflect.DeepEqual(m.Comments, []comment{{1, "First"}, {2, "Second"}}) ||
		m.CommentCoverage != "traversed" || len(m.Omissions) != 0 || original.ReviewID == "" {
		t.Fatalf("unexpected snapshot: %d %+v", status, original)
	}
	data, _ := json.MarshalIndent(original, "", "  ")
	t.Logf("GET %s\n%s", route, data)
	t.Run("replay", func(t *testing.T) {
		if s, code := run("ok"); code != 200 || !reflect.DeepEqual(s, original) {
			t.Fatalf("unstable snapshot: %d %+v", code, s)
		}
	})
	t.Run("edited_comment", func(t *testing.T) {
		if s, code := run("edit"); code != 200 || s.ReviewID == original.ReviewID {
			t.Fatal("comment edit must change identity")
		}
	})
	t.Run("incomplete_page", func(t *testing.T) {
		s, code := run("missing")
		if code != 200 || s.Manifest.CommentCoverage != "partial" || len(s.Manifest.Comments) != 1 ||
			!reflect.DeepEqual(s.Manifest.Omissions, []string{"comments_incomplete"}) || s.ReviewID == original.ReviewID {
			t.Fatalf("partial coverage lost: %d %+v", code, s)
		}
	})
	for mode, want := range map[string]int{"moved": 409, "short": 422} {
		t.Run(mode, func(t *testing.T) {
			if s, code := run(mode); code != want || s.ReviewID != "" {
				t.Fatalf("expected %d, got %d %+v", want, code, s)
			}
		})
	}
	t.Run("access_before_fetch", func(t *testing.T) {
		h := gateway(nil, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected upstream read") }))
		for _, c := range []struct {
			method, path string
			want         int
		}{{"POST", route, 405}, {"GET", "/v1/repos/other/pulls/7/snapshot", 404}} {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(c.method, c.path, nil))
			if w.Code != c.want {
				t.Errorf("%s %s got %d", c.method, c.path, w.Code)
			}
		}
	})
}
