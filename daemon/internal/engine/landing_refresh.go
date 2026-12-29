package engine

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

var landingName = regexp.MustCompile(`[\pL_][\pL\pN_]*`)

func landedRename(landed, approved []publish.LandingRename) ([]string, bool) {
	var old, next string
	for _, p := range landed {
		if !utf8.ValidString(p.Before) || !utf8.ValidString(p.After) || strings.ContainsRune(p.Before, 0) {
			return nil, false
		}
		a, b := landingName.FindAllString(p.Before, -1), landingName.FindAllString(p.After, -1)
		if len(a) != len(b) {
			return nil, false
		}
		for i, name := range a {
			if name == b[i] {
				continue
			}
			if old == "" {
				old, next = name, b[i]
			}
			if name != old || b[i] != next {
				return nil, false
			}
		}
		if old == "" || slices.Contains(a, next) || slices.Contains(b, old) {
			return nil, false
		}
	}
	var pkg string
	if old == "" || !token.IsIdentifier(next) || next == "_" || !renameSites(&pkg, landed, old, next, false) || !renameSites(&pkg, approved, old, next, true) {
		return nil, false
	}
	replace := func(s string) string {
		return landingName.ReplaceAllStringFunc(s, func(word string) string {
			if word == old {
				return next
			}
			return word
		})
	}
	for _, p := range landed {
		if replace(p.Before) != p.After {
			return nil, false
		}
	}
	var fixed []string
	for _, p := range approved {
		if !utf8.ValidString(p.After) || strings.ContainsRune(p.After, 0) || slices.Contains(landingName.FindAllString(p.After, -1), next) {
			return nil, false
		}
		after := replace(p.After)
		if after == p.After || !slices.ContainsFunc(landed, func(v publish.LandingRename) bool { return v.Path == p.Path && v.Before == p.Before }) {
			return nil, false
		}
		fixed = append(fixed, after)
	}
	return fixed, true
}

func renameSites(pkg *string, pairs []publish.LandingRename, old, next string, approved bool) bool {
	var dir string
	var fixtures []string
	calls := map[string]bool{}
	declarations := 0
	for _, p := range pairs {
		src := p.Before
		if approved {
			src = p.After
		}
		if dir == "" {
			dir = path.Dir(p.Path)
		}
		if path.Dir(p.Path) != dir {
			return false
		}
		if path.Ext(p.Path) == ".txt" {
			fixtures = append(fixtures, strings.TrimSuffix(src, "\n"))
			continue
		}
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, p.Path, src, parser.SkipObjectResolution)
		if err != nil || path.Ext(p.Path) != ".go" || len(file.Imports) != 0 || *pkg != "" && file.Name.Name != *pkg {
			return false
		}
		*pkg = file.Name.Name
		sites := 0
		ast.Inspect(file, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.FuncDecl:
				if node.Recv == nil && node.Name.Name == old {
					declarations++
					sites++
				}
			case *ast.CallExpr:
				if id, ok := node.Fun.(*ast.Ident); ok && id.Name == old {
					calls[src[set.PositionFor(node.Pos(), false).Offset:set.PositionFor(node.End(), false).Offset]] = true
					sites++
				}
			}
			return true
		})
		for _, word := range landingName.FindAllString(src, -1) {
			if word == next {
				return false
			}
			if word == old {
				sites--
			}
		}
		if sites != 0 {
			return false
		}
	}
	for _, fixture := range fixtures {
		if !calls[fixture] {
			return false
		}
	}
	return declarations == 1 && !approved || declarations == 0 && approved && len(calls) != 0
}

func (t *GitPublicationTransport) ReplayLanding(ctx context.Context, checkout PublicationCheckout, repositoryID int64, pr int, head string) (publish.LandingReplay, error) {
	sealed, ok := checkout.(gitPublicationCheckout)
	if !ok || sealed.owner != t || sealed.checkout.RepositoryID() != repositoryID {
		return publish.LandingReplay{}, ErrForeignPublicationCheckout
	}
	if err := t.FetchPullHead(ctx, checkout, pr, head, head); err != nil {
		return publish.LandingReplay{}, err
	}
	return t.transport.ReplayLanding(ctx, sealed.checkout, head, landedRename)
}

func (t *GitPublicationTransport) PushLanding(ctx context.Context, checkout PublicationCheckout, token publish.InstallationToken, effect domain.AutomationEffect, guard func(func() error) error) error {
	sealed, ok := checkout.(gitPublicationCheckout)
	if !ok || sealed.owner != t {
		return ErrForeignPublicationCheckout
	}
	return t.transport.PushLanding(ctx, sealed.checkout, token, effect, guard)
}

func ApprovedLanding(replay publish.LandingReplay, expected []domain.LandingTreeChange, protected, declared, allowed []string) bool {
	permitted := func(delta []domain.LandingTreeChange) bool {
		return LandingChangesPermitted(delta, protected, declared) && LandingChangesPermitted(delta, protected, allowed)
	}
	if !slices.Equal(replay.Before, expected) || !permitted(replay.Before) || len(replay.Commits) == 0 {
		return false
	}
	for _, c := range replay.Commits {
		if !permitted(c.Before) {
			return false
		}
	}
	return true
}

func AuditLanding(replay publish.LandingReplay, expected []domain.LandingTreeChange, protected, declared, allowed []string) bool {
	permitted := func(delta []domain.LandingTreeChange) bool {
		return LandingChangesPermitted(delta, protected, declared) && LandingChangesPermitted(delta, protected, allowed)
	}
	preserved := func(before, after []domain.LandingTreeChange) bool {
		if !permitted(after) || len(before) != len(after) {
			return false
		}
		for i, d := range before {
			v := after[i]
			if d.Path != v.Path || d.Before.Mode != v.Before.Mode || d.After.Mode != v.After.Mode || d.Before == v.Before && d.After != v.After {
				return false
			}
		}
		return true
	}
	if !ApprovedLanding(replay, expected, protected, declared, allowed) || !preserved(replay.Before, replay.Changes) {
		return false
	}
	for _, c := range replay.Commits {
		if !preserved(c.Before, c.Changes) {
			return false
		}
	}
	return true
}
