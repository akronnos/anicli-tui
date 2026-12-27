package i18n

import (
	"encoding/json"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const module = "anicli-tui/"

// code is the program's packages, with the types of what is declared in them.
// Nothing is known of what comes from outside, and tests are left out.
type code struct {
	fset *token.FileSet
	pkgs []*pkg
}

type pkg struct {
	path  string // from internal/ on
	files []*ast.File
	info  *types.Info
}

type loader struct {
	*code
	done map[string]*types.Package
}

func (l *loader) Import(path string) (*types.Package, error) {
	if p, ok := l.done[path]; ok {
		return p, nil
	}
	in, ours := strings.CutPrefix(path, module)
	if !ours { // an empty one: reading the real ones takes half a minute
		p := types.NewPackage(path, path[strings.LastIndex(path, "/")+1:])
		p.MarkComplete()
		l.done[path] = p
		return p, nil
	}
	dir := filepath.Join("..", "..", filepath.FromSlash(in))
	names, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	p := &pkg{path: strings.TrimPrefix(in, "internal/"), info: &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Uses: map[*ast.Ident]types.Object{},
	}}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(l.fset, name, nil, parser.SkipObjectResolution|parser.ParseComments)
		if err != nil {
			return nil, err
		}
		p.files = append(p.files, f)
	}
	conf := types.Config{Importer: l, Error: func(error) {}, FakeImportC: true}
	made, _ := conf.Check(path, l.fset, p.files, p.info) // what is from outside is unknown to it
	l.done[path] = made
	l.pkgs = append(l.pkgs, p)
	return made, nil
}

var program = sync.OnceValues(func() (*code, error) {
	c := &code{fset: token.NewFileSet()}
	l := &loader{code: c, done: map[string]*types.Package{}}
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(dir string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() || d.Name() == "testdata" {
			return err
		}
		if names, _ := filepath.Glob(filepath.Join(dir, "*.go")); !slices.ContainsFunc(names, func(n string) bool { return !strings.HasSuffix(n, "_test.go") }) {
			return nil
		}
		rel, _ := filepath.Rel(root, dir)
		_, err = l.Import(module + filepath.ToSlash(rel))
		return err
	})
	return c, err
})

func load(t *testing.T) *code {
	t.Helper()
	c, err := program()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (c *code) at(n ast.Node) string {
	p := c.fset.Position(n.Pos())
	return strings.TrimPrefix(filepath.ToSlash(p.Filename), "../../internal/") + ":" + strconv.Itoa(p.Line)
}

// ours returns the function of this package that call calls, or "".
func (p *pkg) ours(call *ast.CallExpr) string {
	var id *ast.Ident
	switch f := call.Fun.(type) {
	case *ast.SelectorExpr:
		id = f.Sel
	case *ast.Ident:
		id = f
	default:
		return ""
	}
	fn, ok := p.info.Uses[id].(*types.Func)
	if !ok || fn.Pkg() == nil || fn.Pkg().Path() != module+"internal/i18n" || fn.Signature().Recv() != nil {
		return ""
	}
	return fn.Name()
}

func literal(p *pkg, e ast.Expr) (string, bool) {
	v := p.info.Types[e].Value
	if v == nil || v.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(v), true
}

func isText(t types.Type) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Name() == "Text" && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == module+"internal/i18n"
}

// formats are the functions that take the text as a plain string, for go vet.
var formats = map[string]int{"F": 0, "Printf": 0, "Errorf": 0, "Fprintf": 1}

// used is every text of the program, with where it is.
func (c *code) used() map[string]string {
	out := map[string]string{}
	add := func(n ast.Node, text string) {
		if text != "" && out[text] == "" {
			out[text] = c.at(n)
		}
	}
	for _, p := range c.pkgs {
		if p.path == "i18n" {
			for _, s := range []string{" and "} {
				out[s] = "i18n"
			}
			continue
		}
		for _, f := range p.files {
			ast.Inspect(f, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					if i, ok := formats[p.ours(n)]; ok && len(n.Args) > i {
						if s, ok := literal(p, n.Args[i]); ok {
							add(n.Args[i], s)
						}
					}
				case *ast.BasicLit, *ast.BinaryExpr:
					if tv := p.info.Types[n.(ast.Expr)]; tv.Type != nil && isText(tv.Type) {
						if s, ok := literal(p, n.(ast.Expr)); ok {
							add(n, s)
							return false
						}
					}
				}
				return true
			})
		}
	}
	return out
}

func pairs(t *testing.T) map[string]string {
	t.Helper()
	b, err := os.ReadFile("pt.json")
	if err != nil {
		t.Fatal(err)
	}
	var all map[string]string
	if err := json.Unmarshal(b, &all); err != nil {
		t.Fatal(err)
	}
	return all
}

func TestEveryTextHasItsPortuguese(t *testing.T) {
	c, all := load(t), pairs(t)
	used := c.used()
	if len(used) < 3000 {
		t.Fatalf("found only %d texts in the code", len(used))
	}
	for text, at := range used {
		if _, ok := all[text]; !ok && regexp.MustCompile(`\pL{2}`).MatchString(noVerbs(text)) {
			t.Errorf("%s: %q has no Portuguese in pt.json", at, text)
		}
	}
	for text := range all {
		if used[text] == "" {
			t.Errorf("pt.json: nothing uses %q", text)
		}
	}
}

var verb = regexp.MustCompile(`%(\[\d+\])?[-+# 0]*[\d*]*(\.[\d*]+)?(\[\d+\])?[a-zA-Z%]`)

func noVerbs(s string) string { return verb.ReplaceAllString(strings.SplitN(s, "##", 2)[0], "") }

// verbs are those of a format in the order of their arguments.
func verbs(format string) []string {
	var out []string
	next := 1
	for _, v := range verb.FindAllString(format, -1) {
		if strings.HasSuffix(v, "%") {
			continue
		}
		if i := strings.Index(v, "["); i >= 0 {
			end := strings.Index(v, "]")
			next, _ = strconv.Atoi(v[i+1 : end])
			v = v[:i] + v[end+1:]
		}
		for len(out) < next {
			out = append(out, "")
		}
		out[next-1] = v
		next++
	}
	return out
}

func TestSameVerbs(t *testing.T) {
	for en, pt := range pairs(t) {
		if !strings.Contains(en, "%") && !strings.Contains(pt, "%") {
			continue
		}
		if plain := strings.SplitN(en, "##", 2)[0]; !slices.Equal(verbs(plain), verbs(pt)) {
			t.Errorf("%q takes %q, and in Portuguese %q", en, verbs(plain), verbs(pt))
		}
	}
}

// What is declared before the language is known would stay in English.
func TestNothingTranslatedTooEarly(t *testing.T) {
	c := load(t)
	for _, p := range c.pkgs {
		for _, f := range p.files {
			for _, d := range f.Decls {
				g, ok := d.(*ast.GenDecl)
				if !ok || g.Tok != token.VAR {
					continue
				}
				ast.Inspect(g, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.FuncLit: // it runs later
						return false
					case *ast.CallExpr:
						if name := p.ours(n); name != "" && name != "Error" {
							t.Errorf("%s: i18n.%s runs before the language is known; declare it as i18n.Text", c.at(n), name)
						}
					}
					return true
				})
			}
		}
	}
}

// A conversion to string leaves a text in English, with what follows its ##.
func TestTextsAreNotShownAsTheyAreKept(t *testing.T) {
	c := load(t)
	for _, p := range c.pkgs {
		if p.path == "i18n" {
			continue
		}
		for _, f := range p.files {
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) != 1 || !p.info.Types[call.Fun].IsType() || !isText(p.info.TypeOf(call.Args[0])) {
					return true
				}
				if to, ok := p.info.TypeOf(call.Fun).(*types.Basic); ok && to.Kind() == types.String {
					t.Errorf("%s: %s isn't translated: use i18n.T", c.at(call), types.ExprString(call))
				}
				return true
			})
		}
	}
}

// shown are functions whose texts people read, by the arguments that are.
var shown = map[string][]int{
	"errors.New": {0}, "fmt.Errorf": {0}, "setToast": {0}, "kb": {2, 3}, "MarkDeprecated": {1},
}

// flagWords are the methods of cobra's flags, whose last argument is a help.
var flagWords = regexp.MustCompile(`^(String|Bool|Int|Int64|Float64|Duration|StringSlice|StringArray|Count)(Var)?P?$`)

var (
	words = regexp.MustCompile(`\pL{3}`)
	names = regexp.MustCompile(`(?m)^ +anicli .*$|HTTP|iTunes|AniList|AnimeTosho|SeaDex|MAL|termimg: .*|smb: .*|exec: .*|cover_graphics: use|world (cloud|fansub)|(rclone|ffmpeg|ffprobe|exec|smb)\b[\w ]*:?|--[\w-]+|\w+_\w+|probe`)
)

func TestShownTextsAreTranslated(t *testing.T) {
	c := load(t)
	for _, p := range c.pkgs {
		if p.path == "i18n" || strings.HasSuffix(p.path, "test") {
			continue
		}
		check := func(e ast.Expr, what string) {
			s, ok := literal(p, e)
			if ok && words.MatchString(names.ReplaceAllString(noVerbs(s), "")) && !slices.Contains(sameWords, s) {
				t.Errorf("%s: %s shows %q, which isn't translated", c.at(e), what, s)
			}
		}
		for _, f := range p.files {
			ast.Inspect(f, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					name := types.ExprString(n.Fun)
					last := name[strings.LastIndex(name, ".")+1:]
					for _, i := range append(slices.Clone(shown[name]), shown[last]...) {
						if i < len(n.Args) {
							check(n.Args[i], last)
						}
					}
					if p.path == "cli" && strings.Contains(name, "Flags") && flagWords.MatchString(last) && len(n.Args) > 2 {
						check(n.Args[len(n.Args)-1], "the flag")
					}
				case *ast.KeyValueExpr:
					if k, ok := n.Key.(*ast.Ident); ok && p.path == "cli" && slices.Contains([]string{"Short", "Long", "Example"}, k.Name) {
						check(n.Value, k.Name)
					}
				}
				return true
			})
		}
	}
}

// sameWords are shown as they are in any language, as are errors that only name
// a program, a site or a setting.
var sameWords = []string{"Info", "Stream", "Anitsu", "Nyaa", "AnimeTosho", "Anime", "Layout", "Status", "Cmds", "Login", "FFmpeg", "MAL", "Upload", "Tosho"}

// portugueseWords are those that pt.json has only in Portuguese.
func portugueseWords(t *testing.T) map[string]bool {
	word := regexp.MustCompile(`\pL{3,}`)
	each := func(s string, do func(string)) {
		for _, w := range word.FindAllString(noVerbs(s), -1) {
			do(strings.ToLower(w))
		}
	}
	out, all := map[string]bool{}, pairs(t)
	for _, pt := range all {
		each(pt, func(w string) { out[w] = true })
	}
	for en := range all {
		each(en, func(w string) { delete(out, w) })
	}
	return out
}

// endings are those of Portuguese words that pt.json may not have.
var endings = regexp.MustCompile(`(?i)\pL{2,}(ad[oa]s?|id[oa]s?|ção|ções|mente|[aei]ndo)\b`)

var joiningWords = regexp.MustCompile(`^[ ,]* (e|em|de|do|da|no|na|ou) $`)

// recognise are the files that know Portuguese names of folders and releases,
// or what older versions wrote.
var recognise = []string{
	"catalog/genres.go", "catalog/season_date.go", "catalog/cloud_index.go", "inspect/score.go", "mal/match.go",
	"mux/episode.go", "mux/lang.go", "mux/naming.go", "paths/", "releases/", "seasons/",
}

// kept are names of files that backups and folders have, and what sites say.
var kept = []string{"Selecao-Combinada", ".juntando", ".copiando", "arquivo", "capa.jpg", "capa.jpeg", "capa.png", "MS-Author-Via"}

func TestNoPortugueseInTheCode(t *testing.T) {
	c, portuguese := load(t), portugueseWords(t)
	isPortuguese := func(s string) bool {
		return joiningWords.MatchString(s) || endings.MatchString(s) || slices.ContainsFunc(regexp.MustCompile(`\pL{3,}`).FindAllString(s, -1), func(w string) bool { return portuguese[strings.ToLower(w)] })
	}
	for _, p := range c.pkgs {
		if p.path == "i18n" || strings.HasSuffix(p.path, "test") {
			continue
		}
		for _, f := range p.files {
			at := c.at(f)
			if slices.ContainsFunc(recognise, func(r string) bool { return strings.HasPrefix(at, r) }) {
				continue
			}
			ast.Inspect(f, func(n ast.Node) bool {
				if _, ok := n.(*ast.ImportSpec); ok {
					return false
				}
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				s, _ := strconv.Unquote(lit.Value)
				if strings.Contains(s, "(?") || strings.Contains(s, "_") || strings.Contains(s, "://") || slices.Contains(kept, s) {
					return true // recognises names, or is one of a program or a site
				}
				if isPortuguese(s) {
					t.Errorf("%s: %q looks like Portuguese", c.at(lit), s)
				}
				return true
			})
		}
	}
}
