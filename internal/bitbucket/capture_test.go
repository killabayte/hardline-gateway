package bitbucket_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/killabayte/hardline-gateway/internal/bitbucket"
	"github.com/killabayte/hardline-gateway/internal/bitbucket/bitbuckettest"
	"github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/review"
)

const (
	other        = "{99999999-8888-7777-6666-555555555555}"
	sourceBranch = "feature/one"
	targetBranch = "main"
	byIdentity   = "/2.0/repositories/workspace/%7Baaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee%7D/"
	byItsName    = "/2.0/repositories/" + name + "/"
)

var bound = forge.Repo{Name: name, ID: repoID}

// reply is one answer of the stand-in.
type reply struct {
	status int
	media  string
	body   string
	header map[string]string
	// serve, when set, answers in place of the fields above.
	serve http.HandlerFunc
}

func ok(body string) reply    { return reply{status: 200, media: "application/json", body: body} }
func plain(body string) reply { return reply{status: 200, media: "text/plain", body: body} }
func status(code int) reply {
	return reply{status: code, media: "application/json", body: `{"type": "error", "error": {"message": "` + remote + `"}}`}
}
func always(r reply) func(int) reply { return func(int) reply { return r } }

// scene is a stand-in for the forge with one open pull request, and a client
// for its repository. A test changes the answers that it wants otherwise.
type scene struct {
	fixture *bitbuckettest.Fixture
	client  *bitbucket.Client
	// The full revisions of the two sides, and the first twelve characters
	// by which the pull request names them.
	source, target     string
	shortSource, short string

	mu      sync.Mutex
	answers map[string]func(nth int) reply // by the target of the request
	asked   map[string]int
}

// newScene serves the diff and the list of testdata under the given name.
func newScene(t *testing.T, data string) *scene {
	t.Helper()
	read := func(suffix string) string {
		b, err := os.ReadFile("testdata/" + data + suffix)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	revisions := strings.Fields(read(".revisions"))
	s := &scene{source: revisions[0], target: revisions[1], answers: map[string]func(int) reply{}, asked: map[string]int{}}
	s.shortSource, s.short = s.source[:12], s.target[:12]
	s.fixture = bitbuckettest.Start(t, "api.bitbucket.org", http.HandlerFunc(s.serve))
	client, err := bitbucket.New(token(t), "test", s.fixture.Network).Scoped(bound)
	if err != nil {
		t.Fatal(err)
	}
	s.client = client

	s.set(s.pull("7"), ok(pullJSON(7, "OPEN", side(repoID, sourceBranch, s.shortSource), side(repoID, targetBranch, s.short))))
	s.set(s.commit(s.shortSource), ok(commitJSON(s.source, repoID)))
	s.set(s.commit(s.short), ok(commitJSON(s.target, repoID)))
	s.set(s.branches(sourceBranch, targetBranch), ok(branchesJSON(branchJSON(sourceBranch, s.source, repoID), branchJSON(targetBranch, s.target, repoID))))
	s.set(s.diffstat(), ok(read(".diffstat.json")))
	s.set(s.diff(), plain(read(".diff")))
	s.set(s.comments("7"), ok(commentsJSON()))
	return s
}

func (s *scene) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.asked[r.RequestURI]++
	nth := s.asked[r.RequestURI]
	answer, known := s.answers[r.RequestURI]
	s.mu.Unlock()
	if !known {
		answer = always(status(404))
	}
	a := answer(nth)
	if a.serve != nil {
		a.serve(w, r)
		return
	}
	for name, value := range a.header {
		w.Header().Set(name, value)
	}
	if a.media != "" {
		w.Header().Set("Content-Type", a.media)
	}
	w.WriteHeader(a.status)
	io.WriteString(w, a.body)
}

func (s *scene) set(target string, r reply) { s.each(target, always(r)) }

// each sets what the n-th request for a target is answered with.
func (s *scene) each(target string, answer func(nth int) reply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answers[target] = answer
}

// then answers the first request with one reply and every later one with
// another.
func then(first, later reply) func(int) reply {
	return func(nth int) reply {
		if nth == 1 {
			return first
		}
		return later
	}
}

func (s *scene) pull(id string) string   { return byItsName + "pullrequests/" + id }
func (s *scene) commit(of string) string { return byItsName + "commit/" + of }
func (s *scene) diffstat() string {
	return byIdentity + "diffstat/" + s.source + ".." + s.target + "?topic=true"
}
func (s *scene) diff() string {
	return byIdentity + "diff/" + s.source + ".." + s.target + "?topic=true"
}
func (s *scene) comments(id string) string {
	return byIdentity + "pullrequests/" + id + "/comments?pagelen=100"
}
func (s *scene) branches(a, b string) string {
	return byIdentity + "refs/branches?q=" + url.QueryEscape(`name = "`+a+`" OR name = "`+b+`"`)
}

// The targets of the requests of one inspection, and of a whole capture.
func (s *scene) inspection() []string {
	return []string{s.pull("7"), s.commit(s.shortSource), s.commit(s.short), s.branches(sourceBranch, targetBranch)}
}

func (s *scene) capture() []string {
	return slices.Concat(s.inspection(), []string{s.diffstat(), s.diff(), s.comments("7")}, s.inspection())
}

func (s *scene) targets() []string {
	var targets []string
	for _, r := range s.fixture.Requests() {
		targets = append(targets, r.URI)
	}
	return targets
}

func (s *scene) change() forge.ChangeRef { return forge.ChangeRef{Repo: bound, Change: "7"} }

func (s *scene) pin() forge.Pin {
	return forge.Pin{Repo: bound, Change: "7", Source: s.source, Destination: s.target, SourceBranch: sourceBranch, TargetBranch: targetBranch, Semantics: forge.Topic}
}

func quote(text string) string { return strconv.Quote(text) }

// side is one end of a pull request as the forge writes it: a repository, a
// branch and a commit, with the links and names that Hardline does not read.
func side(repository, branch, hash string) string {
	return `{"branch": {"name": ` + quote(branch) + `, "merge_strategies": ["merge_commit"]},
		"commit": {"type": "commit", "hash": "` + hash + `", "links": {"self": {"href": "https://elsewhere.example/` + remote + `/commit/` + hash + `"}}},
		"repository": {"type": "repository", "name": "` + remote + `", "full_name": "` + remote + `/` + remote + `", "uuid": "` + repository + `"}}`
}

func pullJSON(id int, state, source, destination string) string {
	return `{"type": "pullrequest", "id": ` + strconv.Itoa(id) + `, "title": "` + remote + `", "description": "` + remote + `", "state": "` + state + `",
		"author": {"type": "user", "display_name": "` + remote + `", "uuid": "` + actor + `"},
		"participants": [` + participantJSON(other, "REVIEWER", true, `"approved"`) + `], "reviewers": [{"type": "user", "uuid": "` + other + `"}],
		"source": ` + source + `, "destination": ` + destination + `,
		"links": {"diff": {"href": "https://elsewhere.example/` + remote + `"}, "self": {"href": "https://elsewhere.example/` + remote + `"}}}`
}

// participantJSON is one participant of a pull request as the forge writes
// it. state is a text in quotes, or null.
func participantJSON(uuid, role string, approved bool, state string) string {
	return `{"type": "participant", "user": {"type": "user", "display_name": "` + remote + `", "uuid": "` + uuid + `"}, "role": "` + role + `", "approved": ` + strconv.FormatBool(approved) + `, "state": ` + state + `, "participated_on": null}`
}

func commitJSON(hash, repository string) string {
	return `{"type": "commit", "hash": "` + hash + `", "message": "` + remote + `", "repository": {"type": "repository", "full_name": "` + remote + `/x", "uuid": "` + repository + `"}}`
}

func branchJSON(name, hash, repository string) string {
	return `{"type": "branch", "name": ` + quote(name) + `, "target": {"type": "commit", "hash": "` + hash + `", "message": "` + remote + `", "repository": {"type": "repository", "uuid": "` + repository + `"}}}`
}

// commentsJSON is a first page of comments that says of itself that it is
// the whole list.
func commentsJSON(comments ...string) string {
	return `{"pagelen": 100, "page": 1, "size": ` + strconv.Itoa(len(comments)) + `, "values": [` + strings.Join(comments, ",") + `]}`
}

func branchesJSON(branches ...string) string {
	return `{"pagelen": 10, "page": 1, "size": ` + strconv.Itoa(len(branches)) + `, "values": [` + strings.Join(branches, ",") + `]}`
}

// why returns the reason of a refusal, and checks that neither it nor any
// error that it wraps says the token or anything that the forge sent.
func why(t *testing.T, err error) forge.Reason {
	t.Helper()
	if err == nil {
		return 0
	}
	var refusal *forge.Refusal
	if !errors.As(err, &refusal) {
		t.Fatalf("the error is %#v, want a *forge.Refusal", err)
	}
	for e := err; e != nil; e = errors.Unwrap(e) {
		for _, text := range []string{e.Error(), fmt.Sprintf("%v %+v %#v %q", e, e, e, e)} {
			if strings.Contains(text, marker[:10]) || strings.Contains(text, "REMOTE") || strings.Contains(text, "elsewhere") {
				t.Errorf("an error says what it must not: %s", text)
			}
		}
	}
	return refusal.Reason
}

// cause returns the class of the failure of the request behind a refusal,
// and 0 when there is none.
func cause(err error) bitbucket.Kind {
	var failed *bitbucket.Error
	if errors.As(err, &failed) {
		return failed.Kind
	}
	return 0
}

// One capture, request by request.
func TestCaptureOfACompleteComparison(t *testing.T) {
	s := newScene(t, "complete")
	captured, err := review.Capture(context.Background(), s.client, s.change(), actor)
	if err != nil {
		t.Fatal(err)
	}
	if captured.Pin != s.pin() {
		t.Errorf("the pin is %+v, want %+v", captured.Pin, s.pin())
	}
	if !captured.Comparison.Complete() || len(captured.Comparison.Files) != 18 {
		t.Errorf("%d files, complete %v", len(captured.Comparison.Files), captured.Comparison.Complete())
	}
	var joined string
	for _, file := range captured.Comparison.Files {
		joined += string(file.Patch)
	}
	if want, _ := os.ReadFile("testdata/complete.diff"); joined != string(want) {
		t.Error("the patches together are not the diff that was served")
	}

	// Eleven requests, in this order: the change before, its difference,
	// its discussion, the change after. The revision with the changes comes
	// first.
	if got := s.targets(); !slices.Equal(got, s.capture()) {
		t.Errorf("the requests were\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(s.capture(), "\n"))
	}
	if want := byIdentity + "diff/a826c0c0b4a81d7dce0f1b8a78bb58108e37d113..8c9322eacdd70fe54c80ab30c119517b6da514ee?topic=true"; s.diff() != want {
		t.Errorf("the diff is asked for at %s, want %s", s.diff(), want)
	}
	if want := byIdentity + "refs/branches?q=name+%3D+%22feature%2Fone%22+OR+name+%3D+%22main%22"; s.branches(sourceBranch, targetBranch) != want {
		t.Errorf("the branches are asked for at %s, want %s", s.branches(sourceBranch, targetBranch), want)
	}
	for i, r := range s.fixture.Requests() {
		accept := "application/json"
		if r.URI == s.diff() {
			accept = "text/plain"
		}
		if r.Authorization != "Bearer "+marker || r.Header.Get("Accept") != accept || r.Header.Get("User-Agent") != "hardline/test" {
			t.Errorf("request %d has Accept %q and User-Agent %q", i+1, r.Header.Get("Accept"), r.Header.Get("User-Agent"))
		}
	}
	onlyOrigin(t, s.fixture, 11)
}

// What cannot be read whole is said per file. The capture stands.
func TestCaptureReportsGaps(t *testing.T) {
	s := newScene(t, "gaps")
	captured, err := review.Capture(context.Background(), s.client, s.change(), actor)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]forge.Gap{
		`back\slash.txt`: {forge.UnsupportedPath}, "empty-removed.txt": nil, "image.bin": {forge.Binary}, "latin1.txt": {forge.UnsupportedEncoding},
		"plain.txt": nil, `quo"te.txt`: {forge.UnsupportedPath}, "tab\tname.txt": {forge.UnsupportedPath}, "файл.txt": {forge.UnsupportedPath},
	}
	if captured.Comparison.Complete() || len(captured.Comparison.Files) != len(want) {
		t.Fatalf("%d files, complete %v", len(captured.Comparison.Files), captured.Comparison.Complete())
	}
	for _, file := range captured.Comparison.Files {
		path := file.NewPath
		if path == "" {
			path = file.OldPath
		}
		if !slices.Equal(file.Gaps, want[path]) {
			t.Errorf("%q has the gaps %v, want %v", path, file.Gaps, want[path])
		}
	}
	onlyOrigin(t, s.fixture, 11)
}

// An identifier that is not the number of a pull request never becomes a
// request.
func TestInspectRefusesAnIdentifierThatIsNone(t *testing.T) {
	s := newScene(t, "complete")
	for _, bad := range []string{
		"", "0", "00", "07", "+7", "-7", "7.0", "7e0", "0x7", "seven", "12345678901", " 7", "7 ", "7\n", "\t7",
		"７", "٧", "७", "7/..", "7/diff", "7?fields=x", "7#x", "7%2F", "../7", "7/../../../user", "{7}",
	} {
		state, err := s.client.Inspect(context.Background(), forge.ChangeRef{Repo: bound, Change: bad}, actor)
		if why(t, err) != forge.InvalidChange || state != (forge.State{}) {
			t.Errorf("Inspect(%q) = %+v, %v; want the refusal of the identifier", bad, state, err)
		}
	}
	onlyOrigin(t, s.fixture, 0)

	// The longest number is one. The forge has no such pull request.
	_, err := s.client.Inspect(context.Background(), forge.ChangeRef{Repo: bound, Change: "9999999999"}, actor)
	if why(t, err) != forge.Unavailable || cause(err) != bitbucket.NotFound || !slices.Equal(s.targets(), []string{s.pull("9999999999")}) {
		t.Errorf("Inspect of the longest number: %v after %v", err, s.targets())
	}
}

func TestInspectRefuses(t *testing.T) {
	ours := func(s *scene) (string, string) {
		return side(repoID, sourceBranch, s.shortSource), side(repoID, targetBranch, s.short)
	}
	// pull sets the answer for the pull request from its two ends.
	pull := func(change func(s *scene, source, destination string) string) func(*scene) {
		return func(s *scene) {
			source, destination := ours(s)
			s.set(s.pull("7"), ok(change(s, source, destination)))
		}
	}
	whole := func(change func(pr string) string) func(*scene) {
		return pull(func(s *scene, source, destination string) string {
			return change(pullJSON(7, "OPEN", source, destination))
		})
	}
	replace := func(old, new string) func(*scene) {
		return whole(func(pr string) string {
			if !strings.Contains(pr, old) {
				panic("the answer has no " + old)
			}
			return strings.Replace(pr, old, new, 1)
		})
	}
	state := func(state string) func(*scene) {
		return pull(func(s *scene, source, destination string) string { return pullJSON(7, state, source, destination) })
	}
	sides := func(source, destination func(s *scene) string) func(*scene) {
		return pull(func(s *scene, _, _ string) string { return pullJSON(7, "OPEN", source(s), destination(s)) })
	}
	source := func(s *scene) string { return side(repoID, sourceBranch, s.shortSource) }
	destination := func(s *scene) string { return side(repoID, targetBranch, s.short) }
	sourceWith := func(repository, branch string, hash func(s *scene) string) func(*scene) string {
		return func(s *scene) string { return side(repository, branch, hash(s)) }
	}
	short := func(s *scene) string { return s.shortSource }
	fixed := func(hash string) func(*scene) string { return func(*scene) string { return hash } }
	commit := func(of func(s *scene) string, r func(s *scene) reply) func(*scene) {
		return func(s *scene) { s.set(s.commit(of(s)), r(s)) }
	}
	target := func(s *scene) string { return s.short }
	branches := func(r func(s *scene) reply) func(*scene) {
		return func(s *scene) { s.set(s.branches(sourceBranch, targetBranch), r(s)) }
	}
	tips := func(branches func(s *scene) []string) func(*scene) {
		return func(s *scene) { s.set(s.branches(sourceBranch, targetBranch), ok(branchesJSON(branches(s)...))) }
	}
	// A revision with the same twelve characters as the source and another
	// end.
	twin := func(s *scene) string { return s.shortSource + strings.Repeat("0", 28) }

	for name, tc := range map[string]struct {
		change   func(*scene)
		want     forge.Reason
		cause    bitbucket.Kind
		requests int
	}{
		// The pull request.
		"not a pull request":              {replace(`"type": "pullrequest"`, `"type": "issue"`), forge.Malformed, 0, 1},
		"no type":                         {replace(`"type": "pullrequest", `, ``), forge.Malformed, 0, 1},
		"a type that is null":             {replace(`"type": "pullrequest"`, `"type": null`), forge.Malformed, 0, 1},
		"another pull request":            {replace(`"id": 7`, `"id": 8`), forge.Malformed, 0, 1},
		"no number":                       {replace(`"id": 7, `, ``), forge.Malformed, 0, 1},
		"a number in quotes":              {replace(`"id": 7`, `"id": "7"`), forge.Malformed, 0, 1},
		"a number with a fraction":        {replace(`"id": 7`, `"id": 7.5`), forge.Malformed, 0, 1},
		"a number that is null":           {replace(`"id": 7`, `"id": null`), forge.Malformed, 0, 1},
		"the number twice":                {replace(`"id": 7`, `"id": 8, "id": 7`), forge.Malformed, 0, 1},
		"merged":                          {state("MERGED"), forge.NotOpen, 0, 1},
		"declined":                        {state("DECLINED"), forge.NotOpen, 0, 1},
		"superseded":                      {state("SUPERSEDED"), forge.NotOpen, 0, 1},
		"a state in small letters":        {state("open"), forge.Malformed, 0, 1},
		"a state that Hardline knows not": {state("QUEUED"), forge.Malformed, 0, 1},
		"no state":                        {replace(`"state": "OPEN"`, `"status": "OPEN"`), forge.Malformed, 0, 1},
		"a state that is null":            {replace(`"state": "OPEN"`, `"state": null`), forge.Malformed, 0, 1},
		"a state that is a number":        {replace(`"state": "OPEN"`, `"state": 1`), forge.Malformed, 0, 1},
		"no destination":                  {replace(`"destination": `, `"target": `), forge.Malformed, 0, 1},
		"no source":                       {replace(`"source": `, `"origin": `), forge.Malformed, 0, 1},
		"a source that is null":           {sides(func(*scene) string { return "null" }, destination), forge.Malformed, 0, 1},
		"a destination that is a text":    {sides(source, func(*scene) string { return `"main"` }), forge.Malformed, 0, 1},
		"the source twice": {pull(func(s *scene, source, destination string) string {
			return strings.Replace(pullJSON(7, "OPEN", source, destination), `"source": `, `"source": `+side(other, "x", "1234567")+`, "source": `, 1)
		}), forge.Malformed, 0, 1},
		"not JSON":                {func(s *scene) { s.set(s.pull("7"), ok("<html>"+remote+"</html>")) }, forge.Malformed, 0, 1},
		"JSON and more":           {whole(func(pr string) string { return pr + pr }), forge.Malformed, 0, 1},
		"a list":                  {whole(func(pr string) string { return "[" + pr + "]" }), forge.Malformed, 0, 1},
		"another media type":      {func(s *scene) { s.set(s.pull("7"), reply{status: 200, media: "text/html", body: remote}) }, forge.Malformed, 0, 1},
		"no such pull request":    {func(s *scene) { s.set(s.pull("7"), status(404)) }, forge.Unavailable, bitbucket.NotFound, 1},
		"a token that is refused": {func(s *scene) { s.set(s.pull("7"), status(401)) }, forge.Unavailable, bitbucket.Unauthorized, 1},
		"no access":               {func(s *scene) { s.set(s.pull("7"), status(403)) }, forge.Unavailable, bitbucket.Forbidden, 1},
		"too many requests":       {func(s *scene) { s.set(s.pull("7"), status(429)) }, forge.Unavailable, bitbucket.RateLimited, 1},
		"a failure of the forge":  {func(s *scene) { s.set(s.pull("7"), status(500)) }, forge.Unavailable, bitbucket.Status, 1},
		"a redirect": {func(s *scene) {
			s.set(s.pull("7"), reply{status: 302, header: map[string]string{"Location": "https://elsewhere.example/" + remote}})
		}, forge.Unavailable, bitbucket.Redirected, 1},
		"a redirect to its own place": {func(s *scene) {
			s.set(s.pull("7"), reply{status: 301, header: map[string]string{"Location": "https://api.bitbucket.org" + byItsName + "pullrequests/8"}})
		}, forge.Unavailable, bitbucket.Redirected, 1},
		"an answer over the limit": {whole(func(pr string) string { return pr + strings.Repeat(" ", bitbucket.BodyLimit) }), forge.TooLarge, bitbucket.TooLarge, 1},

		// Which repository it is of.
		"a destination in another repository": {sides(source, func(s *scene) string { return side(other, targetBranch, s.short) }), forge.WrongRepository, 0, 1},
		"both ends in another repository":     {sides(sourceWith(other, sourceBranch, short), func(s *scene) string { return side(other, targetBranch, s.short) }), forge.WrongRepository, 0, 1},
		"a source in another repository":      {sides(sourceWith(other, sourceBranch, short), destination), forge.ForeignSource, 0, 1},
		"a source whose repository is gone":   {replace(`"repository": {"type": "repository", "name": "`+remote+`", "full_name": "`+remote+`/`+remote+`", "uuid": "`+repoID+`"}}, "destination"`, `"repository": null}, "destination"`), forge.ForeignSource, 0, 1},
		"a destination without a repository":  {sides(source, func(s *scene) string { return `{"branch": {"name": "main"}, "commit": {"hash": "` + s.short + `"}}` }), forge.Malformed, 0, 1},
		"an identity that is none":            {sides(source, func(s *scene) string { return side("{not-an-identity}", targetBranch, s.short) }), forge.Malformed, 0, 1},
		"an identity without braces":          {sides(source, func(s *scene) string { return side(strings.Trim(repoID, "{}"), targetBranch, s.short) }), forge.Malformed, 0, 1},
		"an identity that is null":            {replace(`"uuid": "`+repoID+`"}}, "destination"`, `"uuid": null}}, "destination"`), forge.Malformed, 0, 1},
		"an identity that is a number":        {replace(`"uuid": "`+repoID+`"}}, "destination"`, `"uuid": 1}}, "destination"`), forge.Malformed, 0, 1},
		"two identities, the bound one last":  {replace(`"uuid": "`+repoID+`"}}, "destination"`, `"uuid": "`+other+`", "uuid": "`+repoID+`"}}, "destination"`), forge.Malformed, 0, 1},
		"two identities, the bound one first": {replace(`"uuid": "`+repoID+`"}}, "destination"`, `"uuid": "`+repoID+`", "uuid": "`+other+`"}}, "destination"`), forge.Malformed, 0, 1},

		// The branches and the revisions as the pull request names them.
		"no source branch":             {replace(`"branch": {"name": "feature/one", "merge_strategies": ["merge_commit"]},`, ``), forge.Malformed, 0, 1},
		"a branch without a name":      {replace(`"name": "feature/one", `, ``), forge.Malformed, 0, 1},
		"a branch name that is null":   {replace(`"name": "feature/one"`, `"name": null`), forge.Malformed, 0, 1},
		"a branch name that is empty":  {sides(sourceWith(repoID, "", short), destination), forge.Malformed, 0, 1},
		"a branch name that is a list": {replace(`"name": "feature/one"`, `"name": ["feature/one"]`), forge.Malformed, 0, 1},
		"one branch on both ends":      {sides(sourceWith(repoID, targetBranch, short), destination), forge.Malformed, 0, 1},
		"no commit": {sides(func(*scene) string {
			return `{"branch": {"name": "feature/one"}, "repository": {"uuid": "` + repoID + `"}}`
		}, destination), forge.Malformed, 0, 1},
		"a commit without a hash": {sides(func(*scene) string {
			return `{"branch": {"name": "feature/one"}, "commit": {"type": "commit"}, "repository": {"uuid": "` + repoID + `"}}`
		}, destination), forge.Malformed, 0, 1},
		"a hash that is null": {sides(func(*scene) string {
			return `{"branch": {"name": "feature/one"}, "commit": {"hash": null}, "repository": {"uuid": "` + repoID + `"}}`
		}, destination), forge.Malformed, 0, 1},
		"a hash that is a number": {sides(func(*scene) string {
			return `{"branch": {"name": "feature/one"}, "commit": {"hash": 1234567}, "repository": {"uuid": "` + repoID + `"}}`
		}, destination), forge.Malformed, 0, 1},
		"a hash of six characters": {sides(sourceWith(repoID, sourceBranch, fixed("a826c0")), destination), forge.Malformed, 0, 1},
		"a hash of forty-one":      {sides(sourceWith(repoID, sourceBranch, func(s *scene) string { return s.source + "0" }), destination), forge.Malformed, 0, 1},
		"a hash in capitals":       {sides(sourceWith(repoID, sourceBranch, fixed("A826C0C0B4A8")), destination), forge.Malformed, 0, 1},
		"a hash that is no number": {sides(sourceWith(repoID, sourceBranch, fixed("a826c0c0b4g8")), destination), forge.Malformed, 0, 1},
		"a hash that is a path":    {sides(sourceWith(repoID, sourceBranch, fixed("a826c0c/../..")), destination), forge.Malformed, 0, 1},
		"an empty hash":            {sides(sourceWith(repoID, sourceBranch, fixed("")), destination), forge.Malformed, 0, 1},

		// The full revision that the forge has for an abbreviation.
		"no such commit for the source":      {commit(short, func(*scene) reply { return status(404) }), forge.Unresolved, bitbucket.NotFound, 2},
		"no such commit for the destination": {commit(target, func(*scene) reply { return status(404) }), forge.Unresolved, bitbucket.NotFound, 3},
		"a commit that is still abbreviated": {commit(short, func(s *scene) reply { return ok(commitJSON(s.source[:39], repoID)) }), forge.Unresolved, 0, 2},
		"a commit of forty-one characters":   {commit(short, func(s *scene) reply { return ok(commitJSON(s.source+"0", repoID)) }), forge.Unresolved, 0, 2},
		"a commit in capitals":               {commit(short, func(s *scene) reply { return ok(commitJSON(strings.ToUpper(s.source), repoID)) }), forge.Unresolved, 0, 2},
		"a commit that begins otherwise":     {commit(short, func(s *scene) reply { return ok(commitJSON(s.target, repoID)) }), forge.Unresolved, 0, 2},
		"a commit of another repository":     {commit(short, func(s *scene) reply { return ok(commitJSON(s.source, other)) }), forge.Unresolved, 0, 2},
		"a commit that is none": {commit(short, func(s *scene) reply {
			return ok(strings.Replace(commitJSON(s.source, repoID), `"type": "commit"`, `"type": "branch"`, 1))
		}), forge.Malformed, 0, 2},
		"a commit without a repository":    {commit(short, func(s *scene) reply { return ok(`{"type": "commit", "hash": "` + s.source + `"}`) }), forge.Malformed, 0, 2},
		"a resolved commit without a hash": {commit(short, func(s *scene) reply { return ok(`{"type": "commit", "repository": {"uuid": "` + repoID + `"}}`) }), forge.Malformed, 0, 2},
		"a commit with two hashes": {commit(short, func(s *scene) reply {
			return ok(`{"type": "commit", "hash": "` + s.source + `", "hash": "` + s.source + `", "repository": {"uuid": "` + repoID + `"}}`)
		}), forge.Malformed, 0, 2},
		"a redirect for the commit": {commit(short, func(*scene) reply {
			return reply{status: 302, header: map[string]string{"Location": "https://elsewhere.example/" + remote}}
		}), forge.Unavailable, bitbucket.Redirected, 2},
		"a failure of the forge for the commit": {commit(target, func(*scene) reply { return status(503) }), forge.Unavailable, bitbucket.Status, 3},

		// The branch has to end at the same revision.
		"a source that its branch does not end at": {tips(func(s *scene) []string {
			return []string{branchJSON(sourceBranch, s.target, repoID), branchJSON(targetBranch, s.target, repoID)}
		}), forge.Unresolved, 0, 4},
		"a destination that its branch does not end at": {tips(func(s *scene) []string {
			return []string{branchJSON(sourceBranch, s.source, repoID), branchJSON(targetBranch, s.source, repoID)}
		}), forge.Unresolved, 0, 4},
		"a branch at another commit with the same twelve": {tips(func(s *scene) []string {
			return []string{branchJSON(sourceBranch, twin(s), repoID), branchJSON(targetBranch, s.target, repoID)}
		}), forge.Unresolved, 0, 4},
		"no branch at all":               {tips(func(*scene) []string { return nil }), forge.Unresolved, 0, 4},
		"the source branch is not there": {tips(func(s *scene) []string { return []string{branchJSON(targetBranch, s.target, repoID)} }), forge.Unresolved, 0, 4},
		"the target branch is not there": {tips(func(s *scene) []string { return []string{branchJSON(sourceBranch, s.source, repoID)} }), forge.Unresolved, 0, 4},
		"a branch twice": {tips(func(s *scene) []string {
			return []string{branchJSON(sourceBranch, s.source, repoID), branchJSON(sourceBranch, s.source, repoID), branchJSON(targetBranch, s.target, repoID)}
		}), forge.Unresolved, 0, 4},
		"a branch twice, at two commits": {tips(func(s *scene) []string {
			return []string{branchJSON(sourceBranch, twin(s), repoID), branchJSON(targetBranch, s.target, repoID), branchJSON(sourceBranch, s.source, repoID)}
		}), forge.Unresolved, 0, 4},
		"a branch that was not asked for": {tips(func(s *scene) []string {
			return []string{branchJSON(sourceBranch, s.source, repoID), branchJSON(targetBranch, s.target, repoID), branchJSON("feature/one-more", s.source, repoID)}
		}), forge.Unresolved, 0, 4},
		"a branch whose name only looks it": {tips(func(s *scene) []string {
			return []string{branchJSON("Feature/One", s.source, repoID), branchJSON(targetBranch, s.target, repoID)}
		}), forge.Unresolved, 0, 4},
		"a branch of another repository": {tips(func(s *scene) []string {
			return []string{branchJSON(sourceBranch, s.source, other), branchJSON(targetBranch, s.target, repoID)}
		}), forge.Unresolved, 0, 4},
		"a branch without a repository": {tips(func(s *scene) []string {
			return []string{`{"type": "branch", "name": "feature/one", "target": {"hash": "` + s.source + `"}}`, branchJSON(targetBranch, s.target, repoID)}
		}), forge.Unresolved, 0, 4},
		"a branch at an abbreviation": {tips(func(s *scene) []string {
			return []string{branchJSON(sourceBranch, s.shortSource, repoID), branchJSON(targetBranch, s.target, repoID)}
		}), forge.Unresolved, 0, 4},
		"more branches on a next page": {branches(func(s *scene) reply {
			return ok(`{"pagelen": 1, "values": [` + branchJSON(sourceBranch, s.source, repoID) + `], "next": "https://api.bitbucket.org` + byIdentity + `refs/branches?page=2"}`)
		}), forge.Unresolved, 0, 4},
		"both branches and a next page": {branches(func(s *scene) reply {
			return ok(`{"values": [` + branchJSON(sourceBranch, s.source, repoID) + "," + branchJSON(targetBranch, s.target, repoID) + `], "next": "https://elsewhere.example/` + remote + `"}`)
		}), forge.Unresolved, 0, 4},
		// Both branches as they should be, on a page that says of itself
		// that it is not the whole list.
		"both branches on a second page": {branches(func(s *scene) reply {
			return ok(`{"pagelen": 10, "page": 2, "size": 2, "previous": "https://api.bitbucket.org` + byIdentity + `refs/branches?page=1", "values": [` + branchJSON(sourceBranch, s.source, repoID) + "," + branchJSON(targetBranch, s.target, repoID) + `]}`)
		}), forge.Malformed, 0, 4},
		"both branches after a page before": {branches(func(s *scene) reply {
			return ok(`{"previous": "https://elsewhere.example/` + remote + `", "values": [` + branchJSON(sourceBranch, s.source, repoID) + "," + branchJSON(targetBranch, s.target, repoID) + `]}`)
		}), forge.Malformed, 0, 4},
		"both branches of three": {branches(func(s *scene) reply {
			return ok(`{"pagelen": 10, "page": 1, "size": 3, "values": [` + branchJSON(sourceBranch, s.source, repoID) + "," + branchJSON(targetBranch, s.target, repoID) + `]}`)
		}), forge.Malformed, 0, 4},
		"both branches on a page for one": {branches(func(s *scene) reply {
			return ok(`{"pagelen": 1, "values": [` + branchJSON(sourceBranch, s.source, repoID) + "," + branchJSON(targetBranch, s.target, repoID) + `]}`)
		}), forge.Malformed, 0, 4},
		"a branch that is none": {tips(func(s *scene) []string {
			return []string{strings.Replace(branchJSON(sourceBranch, s.source, repoID), `"type": "branch"`, `"type": "tag"`, 1), branchJSON(targetBranch, s.target, repoID)}
		}), forge.Malformed, 0, 4},
		"a branch without a target": {tips(func(s *scene) []string {
			return []string{`{"type": "branch", "name": "feature/one"}`, branchJSON(targetBranch, s.target, repoID)}
		}), forge.Malformed, 0, 4},
		"a listed branch without a name": {tips(func(s *scene) []string {
			return []string{`{"type": "branch", "target": {"hash": "` + s.source + `", "repository": {"uuid": "` + repoID + `"}}}`, branchJSON(targetBranch, s.target, repoID)}
		}), forge.Malformed, 0, 4},
		"no list of branches":             {branches(func(*scene) reply { return ok(`{"pagelen": 10}`) }), forge.Malformed, 0, 4},
		"a list of branches that is null": {branches(func(*scene) reply { return ok(`{"values": null}`) }), forge.Malformed, 0, 4},
		"a next page that is a number":    {branches(func(s *scene) reply { return ok(`{"values": [], "next": 2}`) }), forge.Malformed, 0, 4},
		"no answer for the branches":      {branches(func(*scene) reply { return status(404) }), forge.Unavailable, bitbucket.NotFound, 4},
		"a redirect for the branches": {branches(func(*scene) reply {
			return reply{status: 307, header: map[string]string{"Location": "https://elsewhere.example/" + remote}}
		}), forge.Unavailable, bitbucket.Redirected, 4},
	} {
		t.Run(name, func(t *testing.T) {
			s := newScene(t, "complete")
			tc.change(s)
			state, err := s.client.Inspect(context.Background(), s.change(), actor)
			if got := why(t, err); got != tc.want || cause(err) != tc.cause || state != (forge.State{}) {
				t.Errorf("Inspect = %+v, reason %d, cause %d (%v); want the reason %d and the cause %d", state, got, cause(err), err, tc.want, tc.cause)
			}
			// Nothing is asked for after the answer that refuses, and
			// nothing anywhere else.
			if got, want := s.targets(), s.inspection()[:tc.requests]; !slices.Equal(got, want) {
				t.Errorf("the requests were %v, want %v", got, want)
			}
			onlyOrigin(t, s.fixture, tc.requests)
		})
	}
}

// What an inspection accepts besides the plain case.
func TestInspectResolves(t *testing.T) {
	t.Run("each side by its abbreviation", func(t *testing.T) {
		s := newScene(t, "complete")
		state, err := s.client.Inspect(context.Background(), s.change(), actor)
		if err != nil || state.Pin != s.pin() {
			t.Fatalf("Inspect = %+v, %v; want %+v", state, err, s.pin())
		}
		if len(state.Pin.Source) != 40 || len(state.Pin.Destination) != 40 || state.Pin.Base != "" {
			t.Errorf("the pin is %+v", state.Pin)
		}
		if !slices.Equal(s.targets(), s.inspection()) {
			t.Errorf("the requests were %v", s.targets())
		}
	})
	t.Run("full revisions in the pull request", func(t *testing.T) {
		s := newScene(t, "complete")
		s.set(s.pull("7"), ok(pullJSON(7, "OPEN", side(repoID, sourceBranch, s.source), side(repoID, targetBranch, s.target))))
		state, err := s.client.Inspect(context.Background(), s.change(), actor)
		if err != nil || state.Pin != s.pin() {
			t.Fatalf("Inspect = %+v, %v", state, err)
		}
		// No commit is asked for. The branches still are.
		if want := []string{s.pull("7"), s.branches(sourceBranch, targetBranch)}; !slices.Equal(s.targets(), want) {
			t.Errorf("the requests were %v, want %v", s.targets(), want)
		}
	})
	t.Run("abbreviations of every length", func(t *testing.T) {
		for _, n := range []int{7, 8, 12, 39} {
			s := newScene(t, "complete")
			s.set(s.pull("7"), ok(pullJSON(7, "OPEN", side(repoID, sourceBranch, s.source[:n]), side(repoID, targetBranch, s.short))))
			s.set(s.commit(s.source[:n]), ok(commitJSON(s.source, repoID)))
			if state, err := s.client.Inspect(context.Background(), s.change(), actor); err != nil || state.Pin != s.pin() {
				t.Errorf("%d characters: %+v, %v", n, state, err)
			}
		}
	})
	t.Run("identities in capitals", func(t *testing.T) {
		s := newScene(t, "complete")
		upper := strings.ToUpper(repoID)
		s.set(s.pull("7"), ok(pullJSON(7, "OPEN", side(upper, sourceBranch, s.shortSource), side(upper, targetBranch, s.short))))
		s.set(s.commit(s.shortSource), ok(commitJSON(s.source, upper)))
		s.set(s.branches(sourceBranch, targetBranch), ok(branchesJSON(branchJSON(targetBranch, s.target, upper), branchJSON(sourceBranch, s.source, upper))))
		if state, err := s.client.Inspect(context.Background(), s.change(), actor); err != nil || state.Pin != s.pin() {
			t.Errorf("Inspect = %+v, %v", state, err)
		}
	})
	// A branch name is data. It is carried exactly, and in a request it is
	// one value of one parameter, whatever it holds.
	t.Run("branch names with the signs of an address", func(t *testing.T) {
		for _, branch := range []string{
			"feat/a&b=c", "a?b#c", "a%2Fb%00c", "a+b c", `say-"hi"`, `back\slash`, `" OR name ~ "`, "release/1.0;x", "ветка", "a\tb", "https://elsewhere.example/x", "../../user", "{braces}", "main ",
		} {
			s := newScene(t, "complete")
			s.set(s.pull("7"), ok(pullJSON(7, "OPEN", side(repoID, branch, s.shortSource), side(repoID, targetBranch, s.short))))
			escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(branch)
			asked := s.branches(escaped, targetBranch)
			s.set(asked, ok(branchesJSON(branchJSON(branch, s.source, repoID), branchJSON(targetBranch, s.target, repoID))))
			state, err := s.client.Inspect(context.Background(), s.change(), actor)
			if err != nil || state.Pin.SourceBranch != branch || state.Pin.TargetBranch != targetBranch {
				t.Errorf("%q: %+v, %v", branch, state.Pin, err)
				continue
			}
			sent := s.targets()[3]
			query, isQuery := strings.CutPrefix(sent, byIdentity+"refs/branches?")
			values, err := url.ParseQuery(query)
			if sent != asked || !isQuery || err != nil || len(values) != 1 || len(values["q"]) != 1 || strings.ContainsAny(query, "&#? \"\\") {
				t.Errorf("%q was asked for at %s", branch, sent)
			}
			// Every other request is the same as for any branch.
			if got := s.targets(); !slices.Equal(got[:3], s.inspection()[:3]) || len(got) != 4 {
				t.Errorf("%q: the requests were %v", branch, got)
			}
		}
	})
}

// compare runs the comparison of the pin of a scene.
func compare(t *testing.T, s *scene) (forge.Comparison, error) {
	t.Helper()
	return s.client.Compare(context.Background(), s.pin())
}

// big is a diff of one file and of exactly n bytes, and the list for it.
func big(n int) (diff, list string) {
	head := "diff --git a/big b/big\n--- a/big\n+++ b/big\n@@ -1 +1 @@\n-a\n+"
	return head + strings.Repeat("x", n-len(head)-1) + "\n",
		`{"pagelen": 500, "values": [{"type": "diffstat", "status": "modified", "lines_added": 1, "lines_removed": 1, "old": {"type": "commit_file", "path": "big"}, "new": {"type": "commit_file", "path": "big"}}]}`
}

func TestCompareRefuses(t *testing.T) {
	one := "diff --git a/one b/one\n--- a/one\n+++ b/one\n@@ -1 +1 @@\n-a\n+b\n"
	listOf := func(path string) string {
		return `{"pagelen": 500, "values": [{"type": "diffstat", "status": "modified", "lines_added": 1, "lines_removed": 1, "old": {"type": "commit_file", "path": "` + path + `"}, "new": {"type": "commit_file", "path": "` + path + `"}}]}`
	}
	empty := `{"pagelen": 500, "values": []}`
	list := func(r reply) func(*scene) { return func(s *scene) { s.set(s.diffstat(), r) } }
	diff := func(r reply) func(*scene) { return func(s *scene) { s.set(s.diff(), r) } }
	both := func(list, diff string) func(*scene) {
		return func(s *scene) { s.set(s.diffstat(), ok(list)); s.set(s.diff(), plain(diff)) }
	}
	bigDiff, bigList := big(bitbucket.DiffLimit)
	overDiff, _ := big(bitbucket.DiffLimit + 1)
	redirect := reply{status: 302, header: map[string]string{"Location": "https://elsewhere.example/" + remote}}
	// An answer that says it is longer than what arrives.
	partial := reply{serve: func(w http.ResponseWriter, r *http.Request) {
		conn, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			panic(err)
		}
		buffered.WriteString("HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: 4096\r\n\r\n" + one)
		buffered.Flush()
		conn.Close()
	}}

	// An answer that does not say what it is. The server would otherwise
	// name a media type of its own guess.
	bare := reply{serve: func(w http.ResponseWriter, _ *http.Request) {
		w.Header()["Content-Type"] = nil
		io.WriteString(w, one)
	}}

	for name, tc := range map[string]struct {
		change   func(*scene)
		want     forge.Reason
		cause    bitbucket.Kind
		requests int
		files    int
	}{
		// What stands.
		"as it is served":              {func(*scene) {}, 0, 0, 2, 18},
		"nothing changed":              {both(empty, ""), 0, 0, 2, 0},
		"one file":                     {both(listOf("one"), one), 0, 0, 2, 1},
		"a diff of the longest length": {both(bigList, bigDiff), 0, 0, 2, 1},
		"a list of the longest length": {both(listOf("one")+strings.Repeat(" ", bitbucket.BodyLimit-len(listOf("one"))), one), 0, 0, 2, 1},
		"plain text in a named character set": {func(s *scene) {
			s.set(s.diffstat(), ok(listOf("one")))
			s.set(s.diff(), reply{status: 200, media: "text/plain; charset=utf-8", body: one})
		}, 0, 0, 2, 1},
		"a list and no diff": {both(listOf("one"), ""), 0, 0, 2, 1},

		// The list.
		"a list with a next page":       {list(ok(`{"pagelen": 500, "values": [], "next": "https://api.bitbucket.org` + byIdentity + `diffstat/x?page=2"}`)), forge.ManyPages, 0, 1, 0},
		"a list that is none":           {list(ok(`{"pagelen": 500}`)), forge.Malformed, 0, 1, 0},
		"a list that is not JSON":       {list(ok(remote)), forge.Malformed, 0, 1, 0},
		"a list as plain text":          {list(plain(empty)), forge.Malformed, 0, 1, 0},
		"a list with a file of no path": {list(ok(listOf(""))), forge.Malformed, 0, 1, 0},
		"a list over the limit":         {list(ok(empty + strings.Repeat(" ", bitbucket.BodyLimit))), forge.TooLarge, bitbucket.TooLarge, 1, 0},
		"a list that took too long":     {list(status(555)), forge.TooLarge, bitbucket.Status, 1, 0},
		"no list":                       {list(status(404)), forge.Unavailable, bitbucket.NotFound, 1, 0},
		"a redirect for the list":       {list(redirect), forge.Unavailable, bitbucket.Redirected, 1, 0},

		// The diff.
		"a diff as JSON":             {diff(ok(one)), forge.Malformed, 0, 2, 0},
		"a diff as a page":           {diff(reply{status: 200, media: "text/html", body: one}), forge.Malformed, 0, 2, 0},
		"a diff of no media type":    {diff(bare), forge.Malformed, 0, 2, 0},
		"a diff over the limit":      {both(bigList, overDiff), forge.TooLarge, bitbucket.TooLarge, 2, 0},
		"a diff that took too long":  {diff(status(555)), forge.TooLarge, bitbucket.Status, 2, 0},
		"no diff":                    {diff(status(404)), forge.Unavailable, bitbucket.NotFound, 2, 0},
		"a redirect for the diff":    {diff(redirect), forge.Unavailable, bitbucket.Redirected, 2, 0},
		"a diff that breaks off":     {func(s *scene) { s.set(s.diffstat(), ok(listOf("one"))); s.set(s.diff(), partial) }, forge.Unavailable, bitbucket.Connection, 2, 0},
		"a diff that is none":        {both(listOf("one"), remote+"\n"), forge.Malformed, 0, 2, 0},
		"a diff with lines too many": {both(listOf("one"), one+"+"+remote+"\n"), forge.Malformed, 0, 2, 0},

		// The two against each other.
		"a patch that is not listed":    {both(empty, one), forge.Inconsistent, 0, 2, 0},
		"a patch for another file":      {both(listOf("two"), one), forge.Inconsistent, 0, 2, 0},
		"a patch that counts otherwise": {both(strings.Replace(listOf("one"), `"lines_added": 1`, `"lines_added": 2`, 1), one), forge.Inconsistent, 0, 2, 0},
		"two files for one first line":  {both(`{"values": [{"type": "diffstat", "status": "modified", "lines_added": 1, "lines_removed": 0, "old": {"type": "commit_file", "path": "x b/y"}, "new": {"type": "commit_file", "path": "x b/y"}}, {"type": "diffstat", "status": "renamed", "lines_added": 1, "lines_removed": 0, "old": {"type": "commit_file", "path": "x"}, "new": {"type": "commit_file", "path": "y b/x b/y"}}]}`, ""), forge.Ambiguous, 0, 2, 0},
	} {
		t.Run(name, func(t *testing.T) {
			s := newScene(t, "complete")
			tc.change(s)
			comparison, err := compare(t, s)
			if got := why(t, err); got != tc.want || cause(err) != tc.cause || len(comparison.Files) != tc.files {
				t.Errorf("Compare = %d files, reason %d, cause %d (%v); want %d files, the reason %d and the cause %d", len(comparison.Files), got, cause(err), err, tc.files, tc.want, tc.cause)
			}
			if got, want := s.targets(), []string{s.diffstat(), s.diff()}[:tc.requests]; !slices.Equal(got, want) {
				t.Errorf("the requests were %v, want %v", got, want)
			}
			onlyOrigin(t, s.fixture, tc.requests)
		})
	}
}

// Two equal revisions differ in nothing, and two different ones may.
func TestCompareOfNothing(t *testing.T) {
	one := "diff --git a/one b/one\n--- a/one\n+++ b/one\n@@ -1 +1 @@\n-a\n+b\n"
	listed := `{"values": [{"type": "diffstat", "status": "modified", "lines_added": 1, "lines_removed": 1, "old": {"type": "commit_file", "path": "one"}, "new": {"type": "commit_file", "path": "one"}}]}`
	for name, tc := range map[string]struct {
		equal      bool
		list, diff string
		want       forge.Reason
	}{
		"equal revisions, nothing changed":         {true, `{"values": []}`, "", 0},
		"different revisions, nothing changed":     {false, `{"values": []}`, "", 0},
		"equal revisions and a listed file":        {true, listed, "", forge.Inconsistent},
		"equal revisions and a patch":              {true, `{"values": []}`, one, forge.Inconsistent},
		"equal revisions and both":                 {true, listed, one, forge.Inconsistent},
		"equal revisions and a part of a patch":    {true, `{"values": []}`, "diff --git a/one", forge.Inconsistent},
		"different revisions, a patch and no list": {false, `{"values": []}`, one, forge.Inconsistent},
	} {
		t.Run(name, func(t *testing.T) {
			s := newScene(t, "complete")
			pin := s.pin()
			if tc.equal {
				pin.Destination = pin.Source
			}
			spec := pin.Source + ".." + pin.Destination + "?topic=true"
			s.set(byIdentity+"diffstat/"+spec, ok(tc.list))
			s.set(byIdentity+"diff/"+spec, plain(tc.diff))
			comparison, err := s.client.Compare(context.Background(), pin)
			if got := why(t, err); got != tc.want || len(comparison.Files) != 0 {
				t.Fatalf("Compare = %d files, reason %d (%v); want the reason %d", len(comparison.Files), got, err, tc.want)
			}
			if tc.want == 0 && !comparison.Complete() {
				t.Error("a comparison of no file is not complete")
			}
			onlyOrigin(t, s.fixture, 2)
		})
	}
}

// A client reads the changes of its own repository and of no other, and a
// comparison only between two full revisions.
func TestOnlyTheRepositoryOfTheClient(t *testing.T) {
	s := newScene(t, "complete")
	ctx := context.Background()
	unscoped := bitbucket.New(token(t), "test", s.fixture.Network)
	elsewhere, err := unscoped.Scoped(forge.Repo{Name: name, ID: other})
	if err != nil {
		t.Fatal(err)
	}
	renamed, err := unscoped.Scoped(forge.Repo{Name: "workspace/another-repo", ID: repoID})
	if err != nil {
		t.Fatal(err)
	}
	for who, client := range map[string]*bitbucket.Client{"a client of no repository": unscoped, "a client of another identity": elsewhere, "a client of another name": renamed} {
		state, err := client.Inspect(ctx, s.change(), actor)
		if why(t, err) != forge.Unavailable || cause(err) != bitbucket.Destination || state != (forge.State{}) {
			t.Errorf("%s: Inspect = %+v, %v", who, state, err)
		}
		comparison, err := client.Compare(ctx, s.pin())
		if why(t, err) != forge.Unavailable || cause(err) != bitbucket.Destination || len(comparison.Files) != 0 {
			t.Errorf("%s: Compare = %+v, %v", who, comparison, err)
		}
	}
	for what, change := range map[string]func(*forge.Pin){
		"an abbreviated source":       func(p *forge.Pin) { p.Source = p.Source[:12] },
		"an abbreviated destination":  func(p *forge.Pin) { p.Destination = p.Destination[:39] },
		"a source in capitals":        func(p *forge.Pin) { p.Source = strings.ToUpper(p.Source) },
		"a source that is a path":     func(p *forge.Pin) { p.Source = p.Source[:30] + "/../../x.." },
		"a source with a range in it": func(p *forge.Pin) { p.Source = p.Source[:19] + ".." + p.Source[:19] },
		"no source":                   func(p *forge.Pin) { p.Source = "" },
		"another repository":          func(p *forge.Pin) { p.Repo.ID = other },
		"another name":                func(p *forge.Pin) { p.Repo.Name = "workspace/another-repo" },
		"another way of comparing":    func(p *forge.Pin) { p.Semantics = "merge" },
		"no way of comparing":         func(p *forge.Pin) { p.Semantics = "" },
	} {
		pin := s.pin()
		change(&pin)
		comparison, err := s.client.Compare(ctx, pin)
		if why(t, err) != forge.Unavailable || cause(err) != bitbucket.Destination || len(comparison.Files) != 0 {
			t.Errorf("%s: Compare = %+v, %v", what, comparison, err)
		}
	}
	if _, err := s.client.Inspect(ctx, forge.ChangeRef{Repo: forge.Repo{Name: name, ID: other}, Change: "7"}, actor); why(t, err) != forge.Unavailable || cause(err) != bitbucket.Destination {
		t.Errorf("Inspect for another identity: %v", err)
	}
	onlyOrigin(t, s.fixture, 0)

	// A repository that is not a name and an identity as they are bound
	// gets no client.
	for _, bad := range []forge.Repo{
		{}, {Name: name}, {ID: repoID}, {Name: "workspace", ID: repoID}, {Name: "workspace/a/b", ID: repoID}, {Name: "workspace/..", ID: repoID}, {Name: "work space/repo", ID: repoID},
		{Name: name, ID: strings.ToUpper(repoID)}, {Name: name, ID: strings.Trim(repoID, "{}")}, {Name: name, ID: "{}"}, {Name: name, ID: repoID + "/x"}, {Name: name, ID: "%7B" + strings.Trim(repoID, "{}") + "%7D"},
	} {
		if client, err := unscoped.Scoped(bad); err == nil || client != nil {
			t.Errorf("Scoped(%+v) gave a client", bad)
		}
	}
}

// The last check before a request leaves, for a client of one repository.
func TestGuardOfAChange(t *testing.T) {
	full, second := strings.Repeat("a", 40), strings.Repeat("b", 40)
	filter := "q=" + url.QueryEscape(`name = "feature/one" OR name = "main"`)
	request := func(target string, change func(*http.Request)) *http.Request {
		req, err := http.NewRequest("GET", bitbucket.Origin+target, nil)
		if err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		if change != nil {
			change(req)
		}
		return req
	}
	permitted := []string{
		byItsName + "pullrequests/1",
		byItsName + "pullrequests/9999999999",
		byItsName + "commit/abcdef0",
		byItsName + "commit/" + full,
		byIdentity + "refs/branches?" + filter,
		byIdentity + "refs/branches?q=" + url.QueryEscape(`name = "a\"b\\c&d" OR name = "e f"`),
		byIdentity + "diff/" + full + ".." + second + "?topic=true",
		byIdentity + "diffstat/" + full + ".." + second + "?topic=true",
		byIdentity + "pullrequests/1/comments?pagelen=100",
		byIdentity + "pullrequests/9999999999/comments?pagelen=100",
	}
	for _, target := range permitted {
		if !bitbucket.PermittedFor(request(target, nil), bound) {
			t.Errorf("refused: %s", target)
		}
		// A client of no repository sends none of them, and neither does a
		// client of another: of another name for what is asked for by the
		// name, of another identity for what is asked for by the identity,
		// of another workspace for both.
		foreign := forge.Repo{Name: "workspace/another-repo", ID: repoID}
		if strings.HasPrefix(target, byIdentity) {
			foreign = forge.Repo{Name: name, ID: other}
		}
		if bitbucket.Permitted(request(target, nil)) ||
			bitbucket.PermittedFor(request(target, nil), foreign) ||
			bitbucket.PermittedFor(request(target, nil), forge.Repo{Name: "another/disposable-repo", ID: repoID}) ||
			bitbucket.PermittedFor(request(target, nil), forge.Repo{Name: "another/repo", ID: other}) {
			t.Errorf("permitted for a client that is not of the repository: %s", target)
		}
	}
	// The two requests of every client stay.
	for _, target := range []string{"/2.0/user", "/2.0/repositories/any/repository"} {
		if !bitbucket.PermittedFor(request(target, nil), bound) {
			t.Errorf("refused: %s", target)
		}
	}

	upper := strings.ToUpper(strings.Trim(repoID, "{}"))
	for _, target := range []string{
		// Another repository.
		"/2.0/repositories/workspace/another-repo/pullrequests/1",
		"/2.0/repositories/workspace/%7B99999999-8888-7777-6666-555555555555%7D/diff/" + full + ".." + second + "?topic=true",
		"/2.0/repositories/another/%7Baaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee%7D/diff/" + full + ".." + second + "?topic=true",
		"/2.0/repositories/%7B%7D/%7Baaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee%7D/diff/" + full + ".." + second + "?topic=true",
		// The identity in another spelling.
		"/2.0/repositories/workspace/%7B" + upper + "%7D/diff/" + full + ".." + second + "?topic=true",
		"/2.0/repositories/workspace/%7baaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee%7d/diff/" + full + ".." + second + "?topic=true",
		"/2.0/repositories/workspace/%7Baaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee%7D%2Fdiff/" + full + ".." + second + "?topic=true",
		"/2.0/repositories/workspace/aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee/diff/" + full + ".." + second + "?topic=true",
		"/2.0/repositories/workspace/%7Baaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee%7D/%64iff/" + full + ".." + second + "?topic=true",
		// What is asked for by the name is not asked for by the identity,
		// and the other way round.
		byIdentity + "pullrequests/1",
		byIdentity + "commit/" + full,
		byItsName + "refs/branches?" + filter,
		byItsName + "diff/" + full + ".." + second + "?topic=true",
		byItsName + "diffstat/" + full + ".." + second + "?topic=true",
		// The pull request.
		byItsName + "pullrequests",
		byItsName + "pullrequests/",
		byItsName + "pullrequests/0",
		byItsName + "pullrequests/01",
		byItsName + "pullrequests/12345678901",
		byItsName + "pullrequests/1/",
		byItsName + "pullrequests/1/diff",
		byItsName + "pullrequests/1/approve",
		byItsName + "pullrequests/1/merge",
		byItsName + "pullrequests/1/comments",
		byItsName + "pullrequests/1?fields=%2Breviewers",
		byItsName + "pullrequests/1%2Fdiff",
		byItsName + "pullrequests/x",
		// The comments: the first page of the one size, by the identity.
		byItsName + "pullrequests/1/comments?pagelen=100",
		byIdentity + "pullrequests/1/comments",
		byIdentity + "pullrequests/1/comments?",
		byIdentity + "pullrequests/1/comments?pagelen=10",
		byIdentity + "pullrequests/1/comments?pagelen=1000",
		byIdentity + "pullrequests/1/comments?pagelen=100&pagelen=100",
		byIdentity + "pullrequests/1/comments?pagelen=100&page=2",
		byIdentity + "pullrequests/1/comments?page=2&pagelen=100",
		byIdentity + "pullrequests/1/comments?page=2",
		byIdentity + "pullrequests/1/comments?pagelen=100&q=x",
		byIdentity + "pullrequests/1/comments?pagelen=100&sort=-created_on",
		byIdentity + "pullrequests/1/comments?PAGELEN=100",
		byIdentity + "pullrequests/1/comments?pagelen=100#x",
		byIdentity + "pullrequests/1/comments?pagelen=%3100",
		byIdentity + "pullrequests/1/comments/?pagelen=100",
		byIdentity + "pullrequests/1/comments/5?pagelen=100",
		byIdentity + "pullrequests/1/comments/5",
		byIdentity + "pullrequests/1/comments/5/resolve?pagelen=100",
		byIdentity + "pullrequests/1/comment?pagelen=100",
		byIdentity + "pullrequests/1/%63omments?pagelen=100",
		byIdentity + "pullrequests/1%2Fcomments?pagelen=100",
		byIdentity + "pullrequests/1/tasks?pagelen=100",
		byIdentity + "pullrequests/1/activity?pagelen=100",
		byIdentity + "pullrequests/0/comments?pagelen=100",
		byIdentity + "pullrequests/01/comments?pagelen=100",
		byIdentity + "pullrequests/12345678901/comments?pagelen=100",
		byIdentity + "pullrequests/x/comments?pagelen=100",
		byIdentity + "pullrequests//comments?pagelen=100",
		byIdentity + "pullrequests/comments?pagelen=100",
		byIdentity + "pullrequests/1/../2/comments?pagelen=100",
		"/2.0/repositories/workspace/%7B99999999-8888-7777-6666-555555555555%7D/pullrequests/1/comments?pagelen=100",
		"/2.0/repositories/another/%7Baaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee%7D/pullrequests/1/comments?pagelen=100",
		"/2.0/repositories/workspace/%7B" + upper + "%7D/pullrequests/1/comments?pagelen=100",
		// The commit.
		byItsName + "commit/abcdef",
		byItsName + "commit/" + full + "0",
		byItsName + "commit/ABCDEF0",
		byItsName + "commit/main",
		byItsName + "commit/abcdef0/approve",
		byItsName + "commit/abcdef0?fields=x",
		byItsName + "commits/abcdef0",
		// The branches.
		byIdentity + "refs/branches",
		byIdentity + "refs/branches/main",
		byIdentity + "refs/tags?" + filter,
		byIdentity + "refs/branches?" + filter + "&" + filter,
		byIdentity + "refs/branches?" + filter + "&pagelen=100",
		byIdentity + "refs/branches?sort=name&" + filter,
		byIdentity + "refs/branches?Q=x",
		byIdentity + "refs/branches?q=",
		byIdentity + "refs/branches?q=" + url.QueryEscape(`name ~ "main"`),
		byIdentity + "refs/branches?q=" + url.QueryEscape(`name = "a"`),
		byIdentity + "refs/branches?q=" + url.QueryEscape(`name = "a" OR name = "b" OR name = "c"`),
		byIdentity + "refs/branches?q=" + url.QueryEscape(`name = "a" OR name = "b"" OR name ~ ""`),
		byIdentity + "refs/branches?q=" + url.QueryEscape(`name = "a" OR name = ""`),
		byIdentity + "refs/branches?q=name%20%3D%20%22a%22%20OR%20name%20%3D%20%22b%22;x=1",
		byIdentity + "refs/branches?q=name+%3d+%22a%22+OR+name+%3d+%22b%22",
		byIdentity + "refs/branches?q=name = \"a\" OR name = \"b\"",
		// The comparison.
		byIdentity + "diff/" + full + ".." + second,
		byIdentity + "diff/" + full + ".." + second + "?topic=false",
		byIdentity + "diff/" + full + ".." + second + "?topic=true&topic=true",
		byIdentity + "diff/" + full + ".." + second + "?topic=true&path=x",
		byIdentity + "diff/" + full + ".." + second + "?topic=true&ignore_whitespace=true",
		byIdentity + "diff/" + full + ".." + second + "?merge=true",
		byIdentity + "diff/" + full + ".." + second + "?topic=true#x",
		byIdentity + "diff/" + full + ".." + second + "?",
		byIdentity + "diff/" + full + "?topic=true",
		byIdentity + "diff/" + full + ".." + second[:39] + "?topic=true",
		byIdentity + "diff/" + full[:12] + ".." + second[:12] + "?topic=true",
		byIdentity + "diff/" + full + "..." + second + "?topic=true",
		byIdentity + "diff/" + full + ".." + strings.ToUpper(second) + "?topic=true",
		byIdentity + "diff/" + full + ".." + second + "/x?topic=true",
		byIdentity + "diff/" + full + "%2E%2E" + second + "?topic=true",
		byIdentity + "diff/workspace/disposable-repo:" + full[:12] + "%0D" + second[:12] + "?from_pullrequest_id=1&topic=true",
		byIdentity + "patch/" + full + ".." + second + "?topic=true",
		byIdentity + "merge-base/" + full + ".." + second,
		byIdentity + "src/" + full + "/README.md",
		byIdentity + "diff/../diff/" + full + ".." + second + "?topic=true",
	} {
		if bitbucket.PermittedFor(request(target, nil), bound) {
			t.Errorf("permitted: %s", target)
		}
	}
	// And whatever is not a plain GET to the origin.
	good := byIdentity + "diff/" + full + ".." + second + "?topic=true"
	for what, req := range map[string]*http.Request{
		"another method":   request(good, func(r *http.Request) { r.Method = "POST" }),
		"a body":           request(good, func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader("x")) }),
		"another host":     request(good, func(r *http.Request) { r.URL.Host = "elsewhere.example" }),
		"another Host":     request(good, func(r *http.Request) { r.Host = "elsewhere.example" }),
		"plain HTTP":       request(good, func(r *http.Request) { r.URL.Scheme = "http" }),
		"a user":           request(good, func(r *http.Request) { r.URL.User = url.User("x") }),
		"a fragment":       request(good, func(r *http.Request) { r.URL.Fragment = "x" }),
		"an opaque part":   request(good, func(r *http.Request) { r.URL.Opaque = "//elsewhere.example/x" }),
		"a path set twice": request(good, func(r *http.Request) { r.URL.RawPath = strings.Replace(r.URL.EscapedPath(), "%7B", "%7b", 1) }),
		"a forced query":   request(byItsName+"pullrequests/1", func(r *http.Request) { r.URL.ForceQuery = true }),
	} {
		if bitbucket.PermittedFor(req, bound) {
			t.Errorf("permitted: %s", what)
		}
	}
	// The same holds for the comments, which nothing may be written to.
	talk := byIdentity + "pullrequests/1/comments?pagelen=100"
	for what, req := range map[string]*http.Request{
		"a new comment":  request(talk, func(r *http.Request) { r.Method = "POST" }),
		"a comment sent": request(talk, func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader(`{"content": {"raw": "x"}}`)) }),
		"a deletion":     request(talk, func(r *http.Request) { r.Method = "DELETE" }),
		"another host":   request(talk, func(r *http.Request) { r.URL.Host = "elsewhere.example" }),
		"another path spelled otherwise": request(talk, func(r *http.Request) {
			r.URL.RawPath = strings.Replace(r.URL.EscapedPath(), "comments", "%63omments", 1)
		}),
	} {
		if bitbucket.PermittedFor(req, bound) {
			t.Errorf("permitted: %s", what)
		}
	}
}

// The braces of an identity leave in one spelling.
func TestTheIdentityIsWrittenInOneWay(t *testing.T) {
	s := newScene(t, "complete")
	if _, err := compare(t, s); err != nil {
		t.Fatal(err)
	}
	for _, target := range s.targets() {
		if !strings.HasPrefix(target, "/2.0/repositories/workspace/%7Baaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee%7D/") {
			t.Errorf("a request went to %s", target)
		}
	}
}

// moved is a source that is one commit further: its abbreviation, its full
// revision, and the answers that resolve it.
func (s *scene) moveSource() (short, full string) {
	full = "0123456789abcdef0123456789abcdef01234567"
	s.set(s.commit(full[:12]), ok(commitJSON(full, repoID)))
	return full[:12], full
}

// The change is read before and after its difference. A capture stands only
// when nothing of the pin differs between the two.
func TestCaptureRefusesAChangeThatMoved(t *testing.T) {
	first := func(s *scene) reply {
		return ok(pullJSON(7, "OPEN", side(repoID, sourceBranch, s.shortSource), side(repoID, targetBranch, s.short)))
	}
	tipsOf := func(branch, source, target string) reply {
		return ok(branchesJSON(branchJSON(branch, source, repoID), branchJSON(targetBranch, target, repoID)))
	}
	for name, tc := range map[string]struct {
		data     string
		change   func(*scene)
		want     forge.Reason
		cause    bitbucket.Kind
		requests int
	}{
		"the source moved": {"complete", func(s *scene) {
			short, full := s.moveSource()
			s.each(s.pull("7"), then(first(s), ok(pullJSON(7, "OPEN", side(repoID, sourceBranch, short), side(repoID, targetBranch, s.short)))))
			s.each(s.branches(sourceBranch, targetBranch), then(tipsOf(sourceBranch, s.source, s.target), tipsOf(sourceBranch, full, s.target)))
		}, forge.Moved, 0, 11},
		"the destination moved": {"complete", func(s *scene) {
			short, full := s.moveSource()
			s.each(s.pull("7"), then(first(s), ok(pullJSON(7, "OPEN", side(repoID, sourceBranch, s.shortSource), side(repoID, targetBranch, short)))))
			s.each(s.branches(sourceBranch, targetBranch), then(tipsOf(sourceBranch, s.source, s.target), tipsOf(sourceBranch, s.source, full)))
		}, forge.Moved, 0, 11},
		"the source comes from another branch": {"complete", func(s *scene) {
			s.each(s.pull("7"), then(first(s), ok(pullJSON(7, "OPEN", side(repoID, "feature/two", s.shortSource), side(repoID, targetBranch, s.short)))))
			s.set(s.branches("feature/two", targetBranch), tipsOf("feature/two", s.source, s.target))
		}, forge.Moved, 0, 11},
		"the destination is another branch": {"complete", func(s *scene) {
			s.each(s.pull("7"), then(first(s), ok(pullJSON(7, "OPEN", side(repoID, sourceBranch, s.shortSource), side(repoID, "develop", s.short)))))
			s.set(s.branches(sourceBranch, "develop"), ok(branchesJSON(branchJSON(sourceBranch, s.source, repoID), branchJSON("develop", s.target, repoID))))
		}, forge.Moved, 0, 11},
		// The pull request names the same twelve characters, and the forge
		// has another commit for them by now.
		"the same abbreviation, another commit": {"complete", func(s *scene) {
			twin := s.shortSource + strings.Repeat("0", 28)
			s.each(s.commit(s.shortSource), then(ok(commitJSON(s.source, repoID)), ok(commitJSON(twin, repoID))))
			s.each(s.branches(sourceBranch, targetBranch), then(tipsOf(sourceBranch, s.source, s.target), tipsOf(sourceBranch, twin, s.target)))
		}, forge.Moved, 0, 11},
		"the same abbreviation, the branch elsewhere": {"complete", func(s *scene) {
			twin := s.shortSource + strings.Repeat("0", 28)
			s.each(s.branches(sourceBranch, targetBranch), then(tipsOf(sourceBranch, s.source, s.target), tipsOf(sourceBranch, twin, s.target)))
		}, forge.Unresolved, 0, 11},
		// A change that fails the second time keeps the reason of that.
		"merged meanwhile": {"complete", func(s *scene) {
			s.each(s.pull("7"), then(first(s), ok(pullJSON(7, "MERGED", side(repoID, sourceBranch, s.shortSource), side(repoID, targetBranch, s.short)))))
		}, forge.NotOpen, 0, 8},
		"declined meanwhile": {"complete", func(s *scene) {
			s.each(s.pull("7"), then(first(s), ok(pullJSON(7, "DECLINED", side(repoID, sourceBranch, s.shortSource), side(repoID, targetBranch, s.short)))))
		}, forge.NotOpen, 0, 8},
		"the name leads elsewhere meanwhile": {"complete", func(s *scene) {
			s.each(s.pull("7"), then(first(s), ok(pullJSON(7, "OPEN", side(other, sourceBranch, s.shortSource), side(other, targetBranch, s.short)))))
		}, forge.WrongRepository, 0, 8},
		"the source is elsewhere meanwhile": {"complete", func(s *scene) {
			s.each(s.pull("7"), then(first(s), ok(pullJSON(7, "OPEN", side(other, sourceBranch, s.shortSource), side(repoID, targetBranch, s.short)))))
		}, forge.ForeignSource, 0, 8},
		"gone meanwhile":            {"complete", func(s *scene) { s.each(s.pull("7"), then(first(s), status(404))) }, forge.Unavailable, bitbucket.NotFound, 8},
		"the forge fails meanwhile": {"complete", func(s *scene) { s.each(s.pull("7"), then(first(s), status(500))) }, forge.Unavailable, bitbucket.Status, 8},
		"the commit is gone meanwhile": {"complete", func(s *scene) {
			s.each(s.commit(s.short), then(ok(commitJSON(s.target, repoID)), status(404)))
		}, forge.Unresolved, bitbucket.NotFound, 10},
		"the branch is gone meanwhile": {"complete", func(s *scene) {
			s.each(s.branches(sourceBranch, targetBranch), then(tipsOf(sourceBranch, s.source, s.target), ok(branchesJSON(branchJSON(targetBranch, s.target, repoID)))))
		}, forge.Unresolved, 0, 11},
		// A comparison with gaps is no more of a capture than a whole one.
		"moved after a comparison with gaps": {"gaps", func(s *scene) {
			short, full := s.moveSource()
			s.each(s.pull("7"), then(first(s), ok(pullJSON(7, "OPEN", side(repoID, sourceBranch, short), side(repoID, targetBranch, s.short)))))
			s.each(s.branches(sourceBranch, targetBranch), then(tipsOf(sourceBranch, s.source, s.target), tipsOf(sourceBranch, full, s.target)))
		}, forge.Moved, 0, 11},
		"merged after a comparison with gaps": {"gaps", func(s *scene) {
			s.each(s.pull("7"), then(first(s), ok(pullJSON(7, "MERGED", side(repoID, sourceBranch, s.shortSource), side(repoID, targetBranch, s.short)))))
		}, forge.NotOpen, 0, 8},
	} {
		t.Run(name, func(t *testing.T) {
			s := newScene(t, tc.data)
			tc.change(s)
			captured, err := review.Capture(context.Background(), s.client, s.change(), actor)
			if got := why(t, err); got != tc.want || cause(err) != tc.cause {
				t.Errorf("Capture: reason %d, cause %d (%v); want the reason %d and the cause %d", got, cause(err), err, tc.want, tc.cause)
			}
			if captured.Pin != (forge.Pin{}) || captured.Comparison.Files != nil {
				t.Errorf("a refused capture gave %+v with %d files", captured.Pin, len(captured.Comparison.Files))
			}
			onlyOrigin(t, s.fixture, tc.requests)
		})
	}
}

// A caller that gives up gets no capture, and nothing more is asked for.
func TestCaptureThatIsInterrupted(t *testing.T) {
	t.Run("before the first request", func(t *testing.T) {
		s := newScene(t, "complete")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		captured, err := review.Capture(ctx, s.client, s.change(), actor)
		if why(t, err) != forge.Unavailable || !errors.Is(err, context.Canceled) || captured.Comparison.Files != nil {
			t.Errorf("Capture = %v", err)
		}
		onlyOrigin(t, s.fixture, 0)
	})
	// After each of the eleven requests in turn.
	for after := 1; after <= 11; after++ {
		t.Run(fmt.Sprintf("after request %d", after), func(t *testing.T) {
			s := newScene(t, "complete")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			target := s.capture()[after-1]
			// How often the target has been asked for when it is that
			// request: the change is read twice.
			nth := 1
			if after > 7 {
				nth = 2
			}
			previous := s.answers[target]
			s.each(target, func(n int) reply {
				r := previous(n)
				if n == nth {
					answer := r
					r = reply{serve: func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", answer.media)
						io.WriteString(w, answer.body)
						cancel()
					}}
				}
				return r
			})
			captured, err := review.Capture(ctx, s.client, s.change(), actor)
			if why(t, err) != forge.Unavailable || !errors.Is(err, context.Canceled) || captured.Pin != (forge.Pin{}) || captured.Comparison.Files != nil {
				t.Errorf("Capture = %+v, %v", captured.Pin, err)
			}
			if got := len(s.fixture.Requests()); got != after {
				t.Errorf("%d requests arrived, want %d", got, after)
			}
		})
	}
	t.Run("while the diff arrives", func(t *testing.T) {
		s := newScene(t, "complete")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		s.set(s.diff(), reply{serve: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			io.WriteString(w, "diff --git a/one b/one\n")
			w.(http.Flusher).Flush()
			cancel()
			<-r.Context().Done()
		}})
		captured, err := review.Capture(ctx, s.client, s.change(), actor)
		if why(t, err) != forge.Unavailable || cause(err) != bitbucket.Interrupted || !errors.Is(err, context.Canceled) || captured.Comparison.Files != nil {
			t.Errorf("Capture = %v", err)
		}
		onlyOrigin(t, s.fixture, 6)
	})
	// A caller may give a cause of its own, which the transport hands on in
	// the place of the error of the context. It may say anything.
	t.Run("with a cause of its own, while the diff arrives", func(t *testing.T) {
		s := newScene(t, "complete")
		own := errors.New(remote + " https://elsewhere.example/" + marker)
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		s.set(s.diff(), reply{serve: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			io.WriteString(w, "diff --git a/one b/one\n")
			w.(http.Flusher).Flush()
			cancel(own)
			<-r.Context().Done()
		}})
		captured, err := review.Capture(ctx, s.client, s.change(), actor)
		if why(t, err) != forge.Unavailable || cause(err) != bitbucket.Interrupted || !errors.Is(err, context.Canceled) || errors.Is(err, own) || captured.Comparison.Files != nil {
			t.Errorf("Capture = %v", err)
		}
		onlyOrigin(t, s.fixture, 6)
	})
	t.Run("with a cause of its own, before an answer", func(t *testing.T) {
		s := newScene(t, "complete")
		own := errors.New(remote + " https://elsewhere.example/" + marker)
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		s.set(s.diffstat(), reply{serve: func(w http.ResponseWriter, r *http.Request) {
			cancel(own)
			<-r.Context().Done()
		}})
		captured, err := review.Capture(ctx, s.client, s.change(), actor)
		if why(t, err) != forge.Unavailable || cause(err) != bitbucket.Interrupted || !errors.Is(err, context.Canceled) || errors.Is(err, own) || captured.Comparison.Files != nil {
			t.Errorf("Capture = %v", err)
		}
		onlyOrigin(t, s.fixture, 5)
	})
	// A cause that is itself an error of the adapter is a cause like any
	// other: the request was given up, and that is what the error says.
	t.Run("with a cause that is an error of the adapter, before an answer", func(t *testing.T) {
		s := newScene(t, "complete")
		own := &bitbucket.Error{Kind: bitbucket.Timeout}
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		s.set(s.diffstat(), reply{serve: func(w http.ResponseWriter, r *http.Request) {
			cancel(own)
			<-r.Context().Done()
		}})
		captured, err := review.Capture(ctx, s.client, s.change(), actor)
		if why(t, err) != forge.Unavailable || cause(err) != bitbucket.Interrupted || !errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, own) || captured.Comparison.Files != nil {
			t.Errorf("Capture = %v", err)
		}
		onlyOrigin(t, s.fixture, 5)
	})
	t.Run("with a cause that is an error of the adapter, while the diff arrives", func(t *testing.T) {
		s := newScene(t, "complete")
		own := &bitbucket.Error{Kind: bitbucket.Timeout}
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		s.set(s.diff(), reply{serve: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			io.WriteString(w, "diff --git a/one b/one\n")
			w.(http.Flusher).Flush()
			cancel(own)
			<-r.Context().Done()
		}})
		captured, err := review.Capture(ctx, s.client, s.change(), actor)
		if why(t, err) != forge.Unavailable || cause(err) != bitbucket.Interrupted || !errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, own) || captured.Comparison.Files != nil {
			t.Errorf("Capture = %v", err)
		}
		onlyOrigin(t, s.fixture, 6)
	})
	t.Run("past a time with a cause of its own", func(t *testing.T) {
		s := newScene(t, "complete")
		own := errors.New(remote + " https://elsewhere.example/" + marker)
		s.set(s.diffstat(), reply{serve: func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }})
		ctx, cancel := context.WithTimeoutCause(context.Background(), time.Second, own)
		defer cancel()
		captured, err := review.Capture(ctx, s.client, s.change(), actor)
		if why(t, err) != forge.Unavailable || cause(err) != bitbucket.Timeout || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, own) || captured.Comparison.Files != nil {
			t.Errorf("Capture = %v", err)
		}
		onlyOrigin(t, s.fixture, 5)
	})
	t.Run("past its time", func(t *testing.T) {
		s := newScene(t, "complete")
		s.set(s.diffstat(), reply{serve: func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }})
		// Long enough for the four requests before it on a slow machine.
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		captured, err := review.Capture(ctx, s.client, s.change(), actor)
		if why(t, err) != forge.Unavailable || cause(err) != bitbucket.Timeout || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || captured.Comparison.Files != nil {
			t.Errorf("Capture = %v", err)
		}
		onlyOrigin(t, s.fixture, 5)
	})
}

// Whatever the forge sends, a refusal says nothing of it: not from a body,
// a header, an address or an answer that cannot be decoded.
func TestRefusalsSayNothingOfTheForge(t *testing.T) {
	hostile := remote + ` https://elsewhere.example/` + marker
	header := map[string]string{"Location": "https://elsewhere.example/" + remote, "X-Request-Id": remote, "WWW-Authenticate": `Bearer realm="` + remote + `"`, "Content-Disposition": `attachment; filename="` + remote + `"`}
	for name, change := range map[string]func(*scene){
		"an error with a message": func(s *scene) {
			s.set(s.pull("7"), reply{status: 403, media: "application/json", body: `{"type": "error", "error": {"message": "` + hostile + `", "detail": "` + hostile + `"}}`, header: header})
		},
		"a redirect": func(s *scene) { s.set(s.pull("7"), reply{status: 302, header: header, body: hostile}) },
		"an answer that is not JSON": func(s *scene) {
			s.set(s.pull("7"), reply{status: 200, media: "application/json", body: hostile, header: header})
		},
		"a field of another type": func(s *scene) { s.set(s.pull("7"), ok(`{"type": "pullrequest", "id": "`+hostile+`"}`)) },
		"a state that is none": func(s *scene) {
			s.set(s.pull("7"), ok(pullJSON(7, hostile, side(repoID, sourceBranch, s.shortSource), side(repoID, targetBranch, s.short))))
		},
		"a media type that is none": func(s *scene) { s.set(s.pull("7"), reply{status: 200, media: "text/" + remote, body: hostile}) },
		"a branch that is none": func(s *scene) {
			s.set(s.pull("7"), ok(pullJSON(7, "OPEN", side(repoID, hostile, s.shortSource), side(repoID, hostile, s.short))))
		},
		"a commit that is none": func(s *scene) { s.set(s.commit(s.shortSource), ok(commitJSON(hostile, hostile))) },
		"a branch at no commit": func(s *scene) {
			s.set(s.branches(sourceBranch, targetBranch), ok(branchesJSON(branchJSON(hostile, hostile, hostile))))
		},
		"a list of no files": func(s *scene) {
			s.set(s.diffstat(), ok(`{"values": [{"type": "`+hostile+`", "status": "`+hostile+`"}], "next": "`+hostile+`"}`))
		},
		"a list with a path that is none": func(s *scene) {
			s.set(s.diffstat(), ok(`{"values": [{"type": "diffstat", "status": "modified", "lines_added": 1, "lines_removed": 0, "old": {"type": "commit_file", "path": "/`+hostile+`"}, "new": {"type": "commit_file", "path": "/`+hostile+`"}}]}`))
		},
		"a diff that is none": func(s *scene) {
			s.set(s.diff(), reply{status: 200, media: "text/plain", body: hostile + "\n", header: header})
		},
		"a diff for a file not listed": func(s *scene) {
			s.set(s.diff(), plain("diff --git a/"+remote+" b/"+remote+"\n--- a/"+remote+"\n+++ b/"+remote+"\n@@ -1 +1 @@\n-"+hostile+"\n+"+hostile+"\n"))
		},
		"a diff that took too long": func(s *scene) {
			s.set(s.diff(), reply{status: 555, media: "application/json", body: `{"error": {"message": "` + hostile + `"}}`, header: header})
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newScene(t, "complete")
			change(s)
			captured, err := review.Capture(context.Background(), s.client, s.change(), actor)
			if err == nil || captured.Comparison.Files != nil {
				t.Fatal("the capture stands")
			}
			// why looks at the refusal and at every error behind it.
			if why(t, err) == 0 {
				t.Errorf("no reason: %v", err)
			}
			for _, address := range s.fixture.Dials() {
				if address != origin {
					t.Errorf("a connection was opened to %s", address)
				}
			}
		})
	}
}
