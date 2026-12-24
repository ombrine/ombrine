package segment

import "testing"

// TestLineBreakCJKTailorings checks the CSS line-break × content-language
// matrix against Chromium 156 (the same probe as the oracle case
// inline/line-break-cjk-classes): for each character X of before, may a
// line break between あ and X ("B") or not ("-"); for each X of after,
// between X and あ; and between two inseparables (‥‥, ……).
func TestLineBreakCJKTailorings(t *testing.T) {
	const before = "ぁっゃゅょゎゕァッャュョヮヵヶㇰㇿー々〻ゝゞヽヾ‐–〜゠・：；･‼⁇⁈⁉！？‥…‧︙°‰′″℃％￠゛゜。、）」"
	const after = "£¥€№＄￡￥"
	const (
		cjOnly   = "BBBBBBBBBBBBBBBBBB------------------------------------- ------- --"
		normalCJ = "BBBBBBBBBBBBBBBBBB--------BB--------------------------- ------- --"
		none     = "------------------------------------------------------- ------- --"
		looseCJ  = "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB----BBBBBBB------ --BBBBB BB"
		loose    = "BBBBBBBBBBBBBBBBBBBBBBBB------------------------------- ------- BB"
	)
	want := map[string][4]string{ // auto, normal, strict, loose
		"ja":      {cjOnly, normalCJ, none, looseCJ},
		"ja-JP":   {cjOnly, normalCJ, none, looseCJ},
		"zh":      {normalCJ, normalCJ, none, looseCJ},
		"zh-Hant": {normalCJ, normalCJ, none, looseCJ},
		"ko":      {cjOnly, normalCJ, cjOnly, looseCJ},
		"yue":     {cjOnly, cjOnly, none, loose},
		"en":      {cjOnly, cjOnly, none, loose},
		"":        {cjOnly, cjOnly, none, loose},
	}
	brk := func(s string, at int, o LineBreakOptions) byte {
		for _, b := range LineBreaks(s, o) {
			if b.Pos == at {
				return 'B'
			}
		}
		return '-'
	}
	for lang, rows := range want {
		for i, lb := range []string{"auto", "normal", "strict", "loose"} {
			o := LineBreakOptions{Lang: lang, Normal: i == 1, Strict: i == 2, Loose: i == 3}
			var got []byte
			for _, c := range before {
				got = append(got, brk("あ"+string(c), len("あ"), o))
			}
			got = append(got, ' ')
			for _, c := range after {
				got = append(got, brk(string(c)+"あ", len(string(c)), o))
			}
			got = append(got, ' ', brk("‥‥", len("‥"), o), brk("……", len("…"), o))
			if string(got) != rows[i] {
				t.Errorf("lang %q line-break %s:\n got  %s\n want %s\n      %s", lang, lb, got, rows[i], before)
			}
		}
	}
}

func TestCJKLang(t *testing.T) {
	for tag, want := range map[string]byte{"ja": 'j', "JA-jp": 'j', "zh_TW": 'z', "zh-Hans-CN": 'z', "ko": 'k',
		"jav": 0, "zho": 0, "kok": 0, "": 0, "j": 0, "en": 0} {
		if got := cjkLang(tag); got != want {
			t.Errorf("cjkLang(%q) = %q, want %q", tag, got, want)
		}
	}
}
