package querycli

import (
	"cmp"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// A single caller-observed checkout for all declared locations. No branch
// lookup, wall clock, git remote or source-file access is involved.
type extractionSnapshot struct {
	Repository    string `json:"github_repository,omitempty"`
	Provider      string `json:"provider,omitempty"`
	RepositoryURL string `json:"repository_url,omitempty"`
	Commit        string `json:"commit"`
	AsOf          string `json:"as_of"`
	Branch        string `json:"branch,omitempty"`
	BranchHead    string `json:"branch_head,omitempty"`
}

const (
	snapshotRevisionPattern = "^[0-9a-f]{40}$"
	// Restrict the authority and each namespace component. In particular
	// credentials, percent escapes and GitLab's /-/ route cannot be supplied.
	hostLabel               = "[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?"
	projectSegment          = "(?:[A-Za-z0-9_]|[.]+[A-Za-z0-9_-])[A-Za-z0-9._-]*"
	repositoryURLPattern    = "^https://" + hostLabel + "(?:[.]" + hostLabel + ")*(?::[0-9]{1,5})?/" + projectSegment + "(?:/" + projectSegment + ")+$"
	githubRepositoryPattern = "^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100}$"
)

var snapshotRevision = regexp.MustCompile(snapshotRevisionPattern)
var githubRepository = regexp.MustCompile(githubRepositoryPattern)

var repositoryURL = regexp.MustCompile(repositoryURLPattern)

func (s extractionSnapshot) validateRepository() error {
	if s.Provider == "" && s.RepositoryURL == "" {
		if !githubRepository.MatchString(s.Repository) || strings.HasSuffix(s.Repository, "/.") || strings.HasSuffix(s.Repository, "/..") {
			return fmt.Errorf("snapshot.github_repository must be a GitHub owner/repository pair")
		}
		return nil
	}
	if s.Repository != "" || (s.Provider != "gitlab" && s.Provider != "github") {
		return fmt.Errorf("supply either snapshot.github_repository or snapshot.provider (github or gitlab) with snapshot.repository_url")
	}
	if !repositoryURL.MatchString(s.RepositoryURL) || strings.HasSuffix(strings.ToLower(s.RepositoryURL), ".git") {
		return fmt.Errorf("snapshot.repository_url must be an HTTPS project URL without a .git suffix, credentials, query or fragment")
	}
	u, err := url.Parse(s.RepositoryURL)
	if err != nil || len(u.Hostname()) > 253 {
		return fmt.Errorf("invalid snapshot.repository_url host")
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return fmt.Errorf("invalid snapshot.repository_url port")
		}
	}
	if s.Provider == "github" && !githubRepository.MatchString(strings.TrimPrefix(u.Path, "/")) {
		return fmt.Errorf("snapshot.repository_url must contain a GitHub owner/repository pair")
	}
	return nil
}

func (s extractionSnapshot) validate() error {
	if err := s.validateRepository(); err != nil {
		return err
	}
	if !snapshotRevision.MatchString(s.Commit) {
		return fmt.Errorf("snapshot.commit must be a full 40-character lowercase commit ID")
	}
	if _, err := time.Parse(time.DateOnly, s.AsOf); err != nil {
		return fmt.Errorf("snapshot.as_of must be a calendar date (YYYY-MM-DD)")
	}
	if (s.Branch == "") != (s.BranchHead == "") {
		return fmt.Errorf("snapshot.branch and snapshot.branch_head must be supplied together")
	}
	if s.Branch == "" {
		return nil
	}
	if !snapshotRevision.MatchString(s.BranchHead) {
		return fmt.Errorf("snapshot.branch_head must be a full 40-character lowercase commit ID")
	}
	// A descriptive short branch name, never a URL component or refspec.
	if strings.HasPrefix(s.Branch, "-") || strings.Contains(s.Branch, "..") || strings.Contains(s.Branch, "@{") || strings.ContainsAny(s.Branch, " ~^:?*[\\") || strings.HasSuffix(s.Branch, ".") || strings.IndexFunc(s.Branch, unicode.IsControl) >= 0 {
		return fmt.Errorf("invalid snapshot.branch")
	}
	for _, part := range strings.Split(s.Branch, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return fmt.Errorf("invalid snapshot.branch")
		}
	}
	return nil
}

func (s extractionSnapshot) link(l sourceLocation) string {
	base := cmp.Or(s.RepositoryURL, "https://github.com/"+s.Repository)
	route, separator := "/blob/", "-L"
	if s.Provider == "gitlab" {
		route, separator = "/-/blob/", "-"
	}
	u := url.URL{Path: route + s.Commit + "/" + l.Source}
	if l.Lines != nil {
		// Use the source view to highlight lines in Markdown.
		switch strings.ToLower(path.Ext(l.Source)) {
		case ".md", ".markdown":
			u.RawQuery = "plain=1"
		}
		u.Fragment = fmt.Sprintf("L%d", l.Lines.Start)
		if l.Lines.End != l.Lines.Start {
			u.Fragment += separator + strconv.Itoa(l.Lines.End)
		}
	}
	return base + u.String()
}

// Compare IDs as supplied. A different tip says nothing about ancestry.
// Existing manual links without a snapshot keep their original semantics.
func (m *extractionEvidence) pinLocations() error {
	s := m.Snapshot
	if s == nil {
		for _, g := range m.Unanalysed {
			if g.Permalink != "" {
				return fmt.Errorf("unanalysed permalink requires snapshot")
			}
		}
		return nil
	}
	if err := s.validate(); err != nil {
		return err
	}
	if s.Branch != "" {
		m.BranchRelation = "different"
		if s.Commit == s.BranchHead {
			m.BranchRelation = "matches"
		}
	}
	for i := range m.Origins {
		o := &m.Origins[i]
		link := s.link(o.sourceLocation)
		if (o.Commit != "" && o.Commit != s.Commit) || (o.Permalink != "" && o.Permalink != link) {
			return fmt.Errorf("target %q conflicts with the declared snapshot", o.TargetID)
		}
		o.Commit, o.Permalink = s.Commit, link
	}
	for i := range m.Unanalysed {
		g := &m.Unanalysed[i]
		link := s.link(g.sourceLocation)
		if g.Permalink != "" && g.Permalink != link {
			return fmt.Errorf("unanalysed source %q conflicts with the declared snapshot", g.Source)
		}
		g.Permalink = link
	}
	return nil
}

func snapshotSchema() map[string]any {
	s := objectSchema([]interface{}{"commit", "as_of"}, map[string]any{
		"provider":          enumSchema([]any{"github", "gitlab"}, "Source hosting provider."),
		"repository_url":    patternStringSchema(repositoryURLPattern, "HTTPS project URL without a .git suffix."),
		"github_repository": patternStringSchema(githubRepositoryPattern, "GitHub owner/repository."),
		"commit":            patternStringSchema(snapshotRevisionPattern, "Revision used for all generated links."),
		"as_of":             map[string]any{"type": "string", "format": "date", "pattern": "^[0-9]{4}-[0-9]{2}-[0-9]{2}$"},
		"branch":            stringSchema("Observed branch name."),
		"branch_head":       patternStringSchema(snapshotRevisionPattern, "Branch head observed on the stated date."),
	})
	s["oneOf"] = []any{map[string]any{"required": []string{"github_repository"}}, map[string]any{"required": []string{"provider", "repository_url"}}}
	s["dependentRequired"] = map[string]any{"provider": []string{"repository_url"}, "repository_url": []string{"provider"}, "branch": []string{"branch_head"}, "branch_head": []string{"branch"}}
	return s
}
