// [INPUT] Synthetic transcripts, alias snapshots and protected literals.
// [OUTPUT] Rule, negative control, concurrency and fixed-point assertions.
// [POS] Tier-0 contract and fuzz tests.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textcleanup

import (
	"slices"
	"strings"
	"sync"
	"testing"
)

func rules(s string) Request {
	return Request{
		RawText: s, Policy: Policy{Enabled: true, MixedSpacing: true, Filenames: true},
		ExactAliases: FreezeAliases(
			Alias{"node", "Node", AliasExact},
			Alias{"node js", "Node.js", AliasExact},
			Alias{"api", "API", AliasExact},
			Alias{"Cloud Code", "CloudCode", AliasSuggest},
		),
		ProtectedTerms: FreezeTerms("保留api词", "frozen node js"),
	}
}

func checkRules(t *testing.T, r Request, want string) Result {
	t.Helper()
	out := Process(r)
	if out.Text != want || out.Changed != (want != r.RawText) || out.Changed != (out.Status == StatusCleaned) || out.Changed != (len(out.AppliedSteps) > 0) {
		t.Fatalf("input %q: got %+v, want %q", r.RawText, out, want)
	}
	r.RawText = out.Text
	if again := Process(r); again.Text != out.Text || again.Changed {
		t.Fatalf("not fixed: %+v", again)
	}
	return out
}

func TestBypass(t *testing.T) {
	off := rules(" api中文\t")
	off.Policy.Enabled = false
	for _, r := range []Request{off, {RawText: " api中文\t"}, {RawText: " api中文\t", Policy: Policy{Enabled: true}}, rules(""), rules(" \t\n"), rules("api\xff"), rules(strings.Repeat("a", maxBytes+1))} {
		if got := checkRules(t, r, r.RawText); got.Status != StatusBypassed || len(got.Suggestions) > 0 {
			t.Fatal(got)
		}
	}
}

func TestWholeWords(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"node js node", "Node.js Node"},
		{"节点node js和api", "节点Node.js和 API"},
		{"node jss NODE JS", "Node jss NODE JS"},
		{"xapi api2 api-client api's api\u0301 api", "xapi api2 api-client api's api\u0301 API"},
		{"(api)，api！", "(API)，API！"},
		{"共100个编号0017号", "共 100 个编号0017号"},
		{"支持API和3个", "支持 API 和 3 个"},
		{"中文，API。7！标点；a", "中文，API。7！标点；a"},
		{" 中  API\t文\n3条 ", " 中  API\t文\n3 条 "},
		{"用École开发", "用 École 开发"},
	} {
		t.Run(tc.input, func(t *testing.T) { checkRules(t, rules(tc.input), tc.want) })
	}
	r := rules("支持api和3个")
	r.Policy.MixedSpacing = false
	checkRules(t, r, "支持API和3个")
}

func TestSuggestions(t *testing.T) {
	for _, s := range []string{"Cloud Code", "Google Cloud Code", "测试 node js Cloud Code"} {
		r := rules(s)
		got := checkRules(t, r, strings.Replace(s, "node js", "Node.js", 1))
		i := strings.Index(s, "Cloud Code")
		if !slices.Equal(got.Suggestions, []Suggestion{{i, i + len("Cloud Code"), "CloudCode"}}) {
			t.Fatal(got)
		}
	}
}

func TestAliasValidation(t *testing.T) {
	for _, tc := range []struct {
		name, s string
		aliases []Alias
		veto    bool
	}{
		{"unclassified", "api", []Alias{{"api", "API", ""}}, false},
		{"negation", "ne ver", []Alias{{"ne ver", "never", AliasExact}}, false},
		{"meaning", "Cloud Code", []Alias{{"Cloud Code", "Other", AliasExact}}, false},
		{"conflict", "api", []Alias{{"api", "API", AliasExact}, {"api", "Api", AliasExact}}, false},
		{"ambiguous", "api", []Alias{{"api", "API", AliasExact}, {"api", "Api", AliasSuggest}}, false},
		{"chain", "api", []Alias{{"api", "Api", AliasExact}, {"Api", "API", AliasExact}}, true},
		{"cycle", "api", []Alias{{"api", "Api", AliasExact}, {"Api", "api", AliasExact}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := rules(tc.s)
			r.ExactAliases = FreezeAliases(tc.aliases...)
			out := checkRules(t, r, tc.s)
			if (out.Status == StatusVetoFallback) != tc.veto {
				t.Fatal(out)
			}
		})
	}
}

// Synthetic reserved host, assembled locally. No link or network access.
const testURL = "https:" + "/" + "/api.invalid/node?key=api#node"

func TestProtected(t *testing.T) {
	for _, s := range []string{
		testURL, `"/My Files/api node"`, "/path/to/api", "./api/node", "~/api/中文A", "C:\\api\\node", "api/node",
		"api_node", "node.api", "api+node@api.invalid", "v1.02", "编号0017号",
		"\x60node js 中文API\x60", "\x60\x60\x60go\napi 中文A \x60node\x60\n\x60\x60\x60",
		"保留api词", "frozen node js", "\x60Cloud Code\x60",
	} {
		t.Run(s, func(t *testing.T) {
			got := checkRules(t, rules("api "+s+" api"), "API "+s+" API")
			if len(got.Suggestions) != 0 {
				t.Fatal(got)
			}
		})
	}
	checkRules(t, rules("api \x60node js"), "api \x60node js")
	r := rules("中A中A中")
	r.ProtectedTerms = FreezeTerms("中A中")
	checkRules(t, r, r.RawText)
}

func TestFilenames(t *testing.T) {
	for _, s := range []string{"文件名 run 点 sh", "保存为 index 点 ts", "文件名为 app 点 go。", "文件名 a 点 py!", "保存为 note 点 txt"} {
		t.Run(s, func(t *testing.T) {
			r := rules(s)
			checkRules(t, r, strings.Replace(s, " 点 ", ".", 1))
			r.Policy.Filenames = false
			checkRules(t, r, s)
			r.Policy.Filenames = true
			r.ProtectedTerms = FreezeTerms("点")
			checkRules(t, r, s)
		})
	}
	for _, s := range []string{"三点开会", "观点很对", "点一下", "好一点", "三点五", "run 点 sh", "文件名 run 点 exe", "文件名 run 点 sh 点 txt", "文件名 /tmp/run 点 sh", "保存为 index 点 ts 吧", "文件名  run 点 sh", "他说文件名 run 点 sh", "“文件名 run 点 sh”"} {
		t.Run(s, func(t *testing.T) { checkRules(t, rules(s), s) })
	}
}

func TestFrozenConcurrent(t *testing.T) {
	entries := []Alias{{"api", "API", AliasExact}}
	terms := []string{"保留api词"}
	r := rules("用api和保留api词")
	r.ExactAliases = FreezeAliases(entries...)
	r.ProtectedTerms = FreezeTerms(terms...)
	entries[0].Target = "changed"
	terms[0] = "api"
	var group sync.WaitGroup
	for range 32 {
		group.Go(func() {
			for range 8 {
				out := Process(r)
				if out.Text != "用 API 和保留api词" {
					t.Error(out)
					return
				}
				out.AppliedSteps[0] = "changed"
			}
		})
	}
	group.Wait()
}

func FuzzFixedPoint(f *testing.F) {
	for _, s := range []string{"node js 支持api和3个", "文件名 run 点 sh", "保留api词", "\x60api", "0017", testURL, "api\xff"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		r := rules(s)
		checkRules(t, r, Process(r).Text)
	})
}
