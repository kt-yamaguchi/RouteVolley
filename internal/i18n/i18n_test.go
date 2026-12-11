package i18n

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Both catalogs must have the same message IDs, and each message the same
// placeholders (names and number formats) in both languages.
func TestCatalogsMatch(t *testing.T) {
	en, ja := Catalog(EN), Catalog(JA)
	if len(en) == 0 {
		t.Fatal("empty English catalog")
	}
	for id, text := range en {
		jt, ok := ja[id]
		if !ok {
			t.Errorf("%s: missing in ja.json", id)
			continue
		}
		pe, pj := placeholderSet(text), placeholderSet(jt)
		if !slices.Equal(pe, pj) {
			t.Errorf("%s: placeholders differ: en %v, ja %v", id, pe, pj)
		}
		for _, tx := range []string{text, jt} {
			if strings.Count(tx, "{") != strings.Count(tx, "}") {
				t.Errorf("%s: unbalanced braces in %q", id, tx)
			}
			if strings.TrimSpace(tx) == "" {
				t.Errorf("%s: empty text", id)
			}
		}
	}
	for id := range ja {
		if _, ok := en[id]; !ok {
			t.Errorf("%s: missing in en.json", id)
		}
	}
}

func placeholderSet(text string) []string {
	ps := Placeholders(text)
	sort.Strings(ps)
	return slices.Compact(ps)
}

func names(text string) []string {
	var out []string
	for _, p := range placeholderSet(text) {
		n, _, _ := strings.Cut(p, ":")
		out = append(out, n)
	}
	sort.Strings(out)
	return slices.Compact(out)
}

var idRe = regexp.MustCompile(`^[a-z]+(\.[a-z0-9_]+)+$`)

// prefixes returns the first segments of all message IDs ("err", "ui", ...).
func prefixes() map[string]bool {
	m := map[string]bool{}
	for id := range Catalog(EN) {
		if p, _, ok := strings.Cut(id, "."); ok {
			m[p] = true
		}
	}
	return m
}

// isID reports whether a string literal looks like a message ID.
func isID(s string, pre map[string]bool) bool {
	if !idRe.MatchString(s) {
		return false
	}
	p, _, _ := strings.Cut(s, ".")
	return pre[p]
}

// IDs built at run time from a prefix (state.<state>, end.<reason>, ...)
// count as used.
var dynamicPrefixes = []string{"state.", "end.", "cli.end.", "ui.sess.", "cli.inject.method."}

const root = "../.."

// Every message ID written in the Go code must exist, and the argument names
// passed with it (name, value pairs) must match its placeholders.
func TestGoCodeUsesKnownIDs(t *testing.T) {
	pre := prefixes()
	cat := Catalog(EN)
	used := map[string]bool{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "node_modules" || strings.HasPrefix(d.Name(), ".")) && path != root {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.BasicLit:
				if s, ok := strLit(x); ok && isID(s, pre) {
					used[s] = true
					if _, ok := cat[s]; !ok {
						t.Errorf("%s: unknown message ID %q", fset.Position(x.Pos()), s)
					}
				}
			case *ast.CallExpr:
				checkCallArgs(t, fset, x, pre, cat)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := scanTS(t, pre, cat)
	for id := range ts {
		used[id] = true
	}
	for id := range cat {
		if used[id] || id == RawID || slices.ContainsFunc(dynamicPrefixes, func(p string) bool { return strings.HasPrefix(id, p) }) {
			continue
		}
		t.Errorf("message %s is not used by the Go code or the Web UI", id)
	}
}

func strLit(x ast.Expr) (string, bool) {
	b, ok := x.(*ast.BasicLit)
	if !ok || b.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(b.Value)
	return s, err == nil
}

// checkCallArgs checks calls of the form f(..., "id", "name", value, ...).
func checkCallArgs(t *testing.T, fset *token.FileSet, c *ast.CallExpr, pre map[string]bool, cat map[string]string) {
	for i, a := range c.Args {
		id, ok := strLit(a)
		if !ok || !isID(id, pre) {
			continue
		}
		text, ok := cat[id]
		if !ok {
			return
		}
		rest := c.Args[i+1:]
		if c.Ellipsis.IsValid() || len(rest)%2 != 0 {
			return // not a name, value list
		}
		var got []string
		for j := 0; j < len(rest); j += 2 {
			n, ok := strLit(rest[j])
			if !ok {
				return
			}
			got = append(got, n)
		}
		sort.Strings(got)
		if want := names(text); !slices.Equal(got, want) {
			t.Errorf("%s: %s: arguments %v, placeholders %v", fset.Position(c.Pos()), id, got, want)
		}
		return
	}
}

var (
	tsLitRe  = regexp.MustCompile(`["'` + "`" + `]([a-z]+(?:\.[a-z0-9_]+)+)["'` + "`" + `]`)
	tsCallRe = regexp.MustCompile(`\bth?\(\s*"([a-z0-9_.]+)"\s*(?:,\s*\{([^{}]*)\})?\s*(?:,\s*\{([^{}]*)\})?\s*\)`)
)

// scanTS checks the message IDs used by the Web UI (web/src/*.ts and
// web/static/index.html): t("id", {name: value}) and th("id", {...}, {...})
// calls, and other ID-like string literals.
func scanTS(t *testing.T, pre map[string]bool, cat map[string]string) map[string]bool {
	used := map[string]bool{}
	files, _ := filepath.Glob(filepath.Join(root, "web/src/*.ts"))
	files = append(files, filepath.Join(root, "web/static/index.html"))
	if len(files) == 0 {
		t.Fatal("no web/src/*.ts files")
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		for _, m := range tsLitRe.FindAllStringSubmatch(src, -1) {
			if isID(m[1], pre) {
				used[m[1]] = true
				if _, ok := cat[m[1]]; !ok {
					t.Errorf("%s: unknown message ID %q", f, m[1])
				}
			}
		}
		for _, m := range tsCallRe.FindAllStringSubmatch(src, -1) {
			text, ok := cat[m[1]]
			if !ok {
				continue
			}
			var got []string
			for _, obj := range m[2:] { // t(id, args) or th(id, args, html)
				got = append(got, objectKeys(obj)...)
			}
			sort.Strings(got)
			got = slices.Compact(got)
			if want := names(text); !slices.Equal(got, want) {
				t.Errorf("%s: t(%q): arguments %v, placeholders %v", f, m[1], got, want)
			}
		}
	}
	return used
}

var tsKeyRe = regexp.MustCompile(`^\s*([A-Za-z_][A-Za-z0-9_]*)\s*(?::|$)`)

// objectKeys returns the keys of the body of a JS object literal
// ("a: f(x, y), b" gives a, b): it splits at commas outside brackets.
func objectKeys(body string) []string {
	var keys []string
	depth, start := 0, 0
	for i := 0; i <= len(body); i++ {
		if i < len(body) {
			switch body[i] {
			case '(', '[':
				depth++
			case ')', ']':
				depth--
			}
			if body[i] != ',' || depth > 0 {
				continue
			}
		}
		if m := tsKeyRe.FindStringSubmatch(body[start:i]); m != nil {
			keys = append(keys, m[1])
		}
		start = i + 1
	}
	return keys
}

func TestObjectKeys(t *testing.T) {
	got := objectKeys(` n, peers: [a, b].join(", "), as: String(x), timeout: f(1, 2) `)
	if !slices.Equal(got, []string{"n", "peers", "as", "timeout"}) {
		t.Errorf("%v", got)
	}
}

func TestFormat(t *testing.T) {
	for _, c := range []struct {
		v    any
		spec string
		want string
	}{
		{1234567, "", "1,234,567"},
		{int64(-1234), "", "-1,234"},
		{uint64(999), "", "999"},
		{1234.5678, "1", "1,234.6"},
		{float64(2000000), "", "2,000,000"},
		{0.5, "", "0.5"},
		{12.3456, "3", "12.346"},
		{"65001", "", "65001"},
		{true, "", "true"},
	} {
		if got := formatValue(c.v, c.spec, EN); got != c.want {
			t.Errorf("%v:%s = %q, want %q", c.v, c.spec, got, c.want)
		}
	}
}

func TestMessages(t *testing.T) {
	inner := New("err.config.as_path", "value", "x")
	outer := New("err.config.block", "n", 2, "err", inner)
	if got := outer.Error(); got != `Route block 2: Invalid AS_PATH "x"` {
		t.Errorf("en: %q", got)
	}
	if got := Localize(outer, JA); got != `経路ブロック2: AS_PATH "x" が不正です` {
		t.Errorf("ja: %q", got)
	}
	if !errors.Is(outer, inner) || ID(outer) != "err.config.block" {
		t.Error("cause or ID lost")
	}
	// Context added by fmt.Errorf is kept as raw text.
	wrapped := fmt.Errorf("ctx: %w", inner)
	if m := Of(wrapped); m.ID != RawID || m.Text(JA) != wrapped.Error() {
		t.Errorf("wrapped: %+v", m)
	}
	// A message decoded from JSON (args as map[string]any, numbers as float64).
	m := Message{ID: "err.config.block", Args: map[string]any{"n": float64(3), "err": map[string]any{"id": "err.config.timeout"}}}
	if got := m.Text(JA); got != "経路ブロック3: タイムアウトは1秒以上にしてください" {
		t.Errorf("decoded: %q", got)
	}
	if got := (Message{ID: "no.such"}).Text(JA); got != "no.such" {
		t.Errorf("unknown: %q", got)
	}
}

func TestLanguages(t *testing.T) {
	for h, want := range map[string]Lang{
		"":                        EN,
		"ja":                      JA,
		"ja-JP,ja;q=0.9,en;q=0.8": JA,
		"en-US,en;q=0.9,ja;q=0.8": EN,
		"fr,ja;q=0.5":             JA,
		"fr,de":                   EN,
		"en;q=0.2,ja;q=0.7":       JA,
	} {
		if got := FromAcceptLanguage(h); got != want {
			t.Errorf("%q: %s, want %s", h, got, want)
		}
	}
	for _, c := range []struct {
		args []string
		want Lang
		err  bool
	}{
		{nil, EN, false},
		{[]string{"run", "-lang", "ja"}, JA, false},
		{[]string{"run", "--lang=ja"}, JA, false},
		{[]string{"-lang", "en"}, EN, false},
		{[]string{"-lang", "fr"}, EN, true},
		{[]string{"-language", "ja"}, EN, false},
	} {
		l, err := FromArgs(c.args)
		if l != c.want || (err != nil) != c.err {
			t.Errorf("%v: %s %v", c.args, l, err)
		}
	}
}
