package config

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// decode turns the bytes of a configuration file into a policy. It is strict:
// an unknown or repeated field, a null, a value of the wrong type, a missing
// required field or anything after the object refuses the whole file.
func decode(data []byte) (*Config, error) {
	raw, err := parse(data)
	if err != nil {
		return nil, err
	}
	return build(raw)
}

// The file as written: which fields are present, before any rule about their
// values is applied. A nil pointer is a field that is absent.
type rawFile struct {
	account         *rawAccount
	hasRepositories bool
	repositories    []rawRepository // in the order of the file
}

type rawAccount struct {
	provider, actorID, credential *string
}

type rawRepository struct {
	alias                          string
	repository, repositoryID, mode *string
	allow                          *[]string
	disclosure                     *bool
}

// A parser reads the file token by token, so that every object in it passes
// through object and every value through a reader that knows its type.
type parser struct{ dec *jsontext.Decoder }

func parse(data []byte) (*rawFile, error) {
	// Repeated names are found by object itself, which can say where they are.
	p := parser{dec: jsontext.NewDecoder(bytes.NewReader(data), jsontext.AllowDuplicateNames(true))}
	raw := &rawFile{}
	err := p.object("", func(name string) error {
		switch name {
		case "account":
			raw.account = &rawAccount{}
			return p.account(raw.account)
		case "repositories":
			raw.hasRepositories = true
			return p.repositories(raw)
		}
		return unknownField("", name)
	})
	if err != nil {
		return nil, err
	}
	if _, err := p.dec.ReadToken(); err != io.EOF {
		return nil, invalid("", "has data after the configuration object")
	}
	return raw, nil
}

func (p *parser) account(a *rawAccount) error {
	return p.object("account", func(name string) (err error) {
		switch name {
		case "provider":
			a.provider, err = p.str("account.provider")
		case "actor_id":
			a.actorID, err = p.str("account.actor_id")
		case "credential":
			a.credential, err = p.str("account.credential")
		default:
			err = unknownField("account", name)
		}
		return err
	})
}

func (p *parser) repositories(raw *rawFile) error {
	return p.object("repositories", func(alias string) error {
		r := rawRepository{alias: alias}
		path := "repositories." + pathName(alias)
		err := p.object(path, func(name string) (err error) {
			field := path + "." + name
			switch name {
			case "repository":
				r.repository, err = p.str(field)
			case "repository_id":
				r.repositoryID, err = p.str(field)
			case "mode":
				r.mode, err = p.str(field)
			case "allow":
				r.allow, err = p.strs(field)
			case "disclosure":
				r.disclosure, err = p.boolean(field)
			default:
				err = unknownField(path, name)
			}
			return err
		})
		if err != nil {
			return err
		}
		raw.repositories = append(raw.repositories, r)
		return nil
	})
}

// object reads one object and calls member for each name in it. member has to
// read the value of that name or return an error. A repeated name is an error.
func (p *parser) object(path string, member func(name string) error) error {
	tok, err := p.dec.ReadToken()
	if err != nil {
		return syntax(err)
	}
	if tok.Kind() != '{' {
		if path == "" {
			return invalid("", "must hold one JSON object")
		}
		return invalid(path, "must be an object")
	}
	seen := map[string]bool{}
	for p.dec.PeekKind() != '}' {
		tok, err := p.dec.ReadToken()
		if err != nil {
			return syntax(err)
		}
		name := tok.String()
		if seen[name] {
			return invalid(path, "has "+quoted(name)+" twice")
		}
		seen[name] = true
		if err := member(name); err != nil {
			return err
		}
	}
	if _, err := p.dec.ReadToken(); err != nil {
		return syntax(err)
	}
	return nil
}

func (p *parser) str(field string) (*string, error) {
	tok, err := p.dec.ReadToken()
	if err != nil {
		return nil, syntax(err)
	}
	if tok.Kind() != '"' {
		return nil, invalid(field, "must be a string")
	}
	s := tok.String()
	return &s, nil
}

func (p *parser) boolean(field string) (*bool, error) {
	tok, err := p.dec.ReadToken()
	if err != nil {
		return nil, syntax(err)
	}
	if k := tok.Kind(); k != 't' && k != 'f' {
		return nil, invalid(field, "must be true or false")
	}
	b := tok.Bool()
	return &b, nil
}

func (p *parser) strs(field string) (*[]string, error) {
	tok, err := p.dec.ReadToken()
	if err != nil {
		return nil, syntax(err)
	}
	if tok.Kind() != '[' {
		return nil, invalid(field, "must be a list of strings")
	}
	list := []string{}
	for p.dec.PeekKind() != ']' {
		tok, err := p.dec.ReadToken()
		if err != nil {
			return nil, syntax(err)
		}
		if tok.Kind() != '"' {
			return nil, invalid(field, "must be a list of strings")
		}
		list = append(list, tok.String())
	}
	if _, err := p.dec.ReadToken(); err != nil {
		return nil, syntax(err)
	}
	return &list, nil
}

// syntax reports text that is not JSON. It says where, and never repeats the
// text of the file or of the decoder's own message.
func syntax(err error) error {
	if err == io.EOF {
		return invalid("", "is empty")
	}
	var se *jsontext.SyntacticError
	if errors.As(err, &se) {
		return invalid("", fmt.Sprintf("is not valid JSON near byte %d", se.ByteOffset))
	}
	return invalid("", "is not valid JSON")
}

func unknownField(path, name string) error {
	return invalid(path, "has an unknown field "+quoted(name))
}

// plainName matches a field name or an alias that a diagnostic may repeat.
// Anything longer or stranger is left out: it is not what belongs there, and
// it could be a secret pasted into the wrong place.
var plainName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func quoted(name string) string {
	if plainName.MatchString(name) {
		return strconv.Quote(name)
	}
	return "(a name that is not shown)"
}

func pathName(name string) string {
	if plainName.MatchString(name) {
		return name
	}
	return "(alias not shown)"
}

var (
	aliasPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	partPattern  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	idPattern    = regexp.MustCompile(`^\{[0-9A-Fa-f]{8}(-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}\}$`)
)

const (
	aliasRule = "an alias has 1 to 64 characters from a-z, 0-9, '.', '_' and '-' and starts with a letter or a digit"
	nameRule  = "must be WORKSPACE/NAME, each part made of letters, digits, '.', '_' and '-'"
	idRule    = `must be "" until it is bound, or a UUID in braces`
)

func validAlias(s string) bool { return aliasPattern.MatchString(s) }

func validName(s string) bool {
	workspace, name, ok := strings.Cut(s, "/")
	return ok && validPart(workspace) && validPart(name)
}

func validPart(s string) bool {
	return partPattern.MatchString(s) && s != "." && s != ".."
}

func validID(s string) bool { return s == "" || idPattern.MatchString(s) }

// build applies the rules about values and returns the policy.
func build(raw *rawFile) (*Config, error) {
	a := raw.account
	switch {
	case a == nil:
		return nil, invalid("account", "is required")
	case a.provider == nil:
		return nil, invalid("account.provider", "is required")
	case *a.provider != ProviderBitbucketCloud:
		return nil, invalid("account.provider", `must be "bitbucket-cloud"`)
	case a.credential == nil:
		return nil, invalid("account.credential", "is required")
	case *a.credential != CredentialKeychain && *a.credential != CredentialEnv:
		return nil, invalid("account.credential", `must be "keychain" or "env"; the token itself never goes into this file`)
	case a.actorID == nil:
		return nil, invalid("account.actor_id", `is required; write "" until the account is bound`)
	case !validID(*a.actorID):
		return nil, invalid("account.actor_id", idRule)
	case !raw.hasRepositories:
		return nil, invalid("repositories", "is required; write {} when there are none")
	}
	cfg := &Config{
		account: Account{provider: *a.provider, credential: *a.credential, actorID: *a.actorID},
		repos:   make(map[string]Repository, len(raw.repositories)),
	}
	// One repository has one policy: a second alias for it could carry wider
	// permissions than the first. Names and identities are plain ASCII here,
	// so lower case compares them without regard to case.
	names, ids := map[string]string{}, map[string]string{}
	for _, r := range raw.repositories {
		if !validAlias(r.alias) {
			return nil, invalid("repositories", "has an alias that is not valid: "+aliasRule)
		}
		field := "repositories." + r.alias + "."
		switch {
		case r.repository == nil:
			return nil, invalid(field+"repository", "is required")
		case !validName(*r.repository):
			return nil, invalid(field+"repository", nameRule)
		case r.repositoryID == nil:
			return nil, invalid(field+"repository_id", `is required; write "" until the repository is bound`)
		case !validID(*r.repositoryID):
			return nil, invalid(field+"repository_id", idRule)
		case r.mode == nil:
			return nil, invalid(field+"mode", `is required: "dry-run" or "live"`)
		case Mode(*r.mode) != ModeDryRun && Mode(*r.mode) != ModeLive:
			return nil, invalid(field+"mode", `must be "dry-run" or "live"`)
		case r.allow == nil:
			return nil, invalid(field+"allow", "is required; write [] to permit nothing")
		// An identity is always bound in dry-run. Without this rule the owner
		// could clear an identity, and the next binding would hand the live
		// permissions to whatever account or repository it finds.
		case Mode(*r.mode) == ModeLive && *a.actorID == "":
			return nil, invalid(field+"mode", `must be "dry-run" while the account is not bound: a new binding never starts live`)
		case Mode(*r.mode) == ModeLive && *r.repositoryID == "":
			return nil, invalid(field+"mode", `must be "dry-run" while the repository is not bound: a new binding never starts live`)
		}
		allow := make([]Action, 0, len(*r.allow))
		for n, name := range *r.allow {
			action, err := ParseAction(name)
			if err != nil {
				return nil, invalid(field+"allow", fmt.Sprintf("entry %d is not an action; the actions are %s", n+1, actionList()))
			}
			if slices.Contains(allow, action) {
				return nil, invalid(field+"allow", fmt.Sprintf("has %q twice", name))
			}
			allow = append(allow, action)
		}
		name, id := strings.ToLower(*r.repository), strings.ToLower(*r.repositoryID)
		if earlier, ok := names[name]; ok {
			return nil, invalid(field+"repository", fmt.Sprintf("is the repository that %q already configures", earlier))
		}
		if earlier, ok := ids[id]; ok && id != "" {
			return nil, invalid(field+"repository_id", fmt.Sprintf("is the identity that %q already has", earlier))
		}
		names[name], ids[id] = r.alias, r.alias
		cfg.repos[r.alias] = Repository{
			alias:      r.alias,
			name:       *r.repository,
			id:         *r.repositoryID,
			mode:       Mode(*r.mode),
			allow:      allow,
			disclosure: r.disclosure == nil || *r.disclosure,
		}
	}
	return cfg, nil
}
