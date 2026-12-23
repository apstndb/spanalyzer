package querycli

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// A single caller-observed checkout for all declared locations. No branch
// lookup, wall clock, git remote or source-file access is involved.
type extractionSnapshot struct {
	Repository string `json:"github_repository"`
	Commit     string `json:"commit"`
	AsOf       string `json:"as_of"`
	Branch     string `json:"branch,omitempty"`
	BranchHead string `json:"branch_head,omitempty"`
}

const (
	githubRevisionPattern   = "^[0-9a-f]{40}$"
	githubRepositoryPattern = "^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100}$"
)

var githubRevision = regexp.MustCompile(githubRevisionPattern)
var githubRepository = regexp.MustCompile(githubRepositoryPattern)

func (s extractionSnapshot) validate() error {
	if !githubRepository.MatchString(s.Repository) || strings.HasSuffix(s.Repository, "/.") || strings.HasSuffix(s.Repository, "/..") {
		return fmt.Errorf("snapshot.github_repository must be a GitHub owner/repository pair")
	}
	if !githubRevision.MatchString(s.Commit) {
		return fmt.Errorf("snapshot.commit must be a full 40-character lowercase GitHub commit ID")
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
	if !githubRevision.MatchString(s.BranchHead) {
		return fmt.Errorf("snapshot.branch_head must be a full 40-character lowercase GitHub commit ID")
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
	u := url.URL{Scheme: "https", Host: "github.com", Path: "/" + s.Repository + "/blob/" + s.Commit + "/" + l.Source}
	if l.Lines != nil {
		// GitHub needs the source view to highlight lines in Markdown.
		switch strings.ToLower(path.Ext(l.Source)) {
		case ".md", ".markdown":
			u.RawQuery = "plain=1"
		}
		u.Fragment = fmt.Sprintf("L%d", l.Lines.Start)
		if l.Lines.End != l.Lines.Start {
			u.Fragment += fmt.Sprintf("-L%d", l.Lines.End)
		}
	}
	return u.String()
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
	s := objectSchema([]interface{}{"github_repository", "commit", "as_of"}, map[string]any{
		"github_repository": patternStringSchema(githubRepositoryPattern, "GitHub owner/repository."),
		"commit":            patternStringSchema(githubRevisionPattern, "Revision used for all generated links."),
		"as_of":             map[string]any{"type": "string", "format": "date", "pattern": "^[0-9]{4}-[0-9]{2}-[0-9]{2}$"},
		"branch":            stringSchema("Observed branch name."),
		"branch_head":       patternStringSchema(githubRevisionPattern, "Branch head observed on the stated date."),
	})
	s["dependentRequired"] = map[string]any{"branch": []string{"branch_head"}, "branch_head": []string{"branch"}}
	return s
}
