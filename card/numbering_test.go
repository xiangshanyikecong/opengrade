package card

import (
	"strings"
	"testing"
)

// 题号可单独设置(如语文卷题号不连续):自定义题号优先;未设的自动接续并跳过
// 其它题已占用的自定义题号(不撞号);主观题题号接在最大客观题号之后;
// 全未设置时与原 1..N 顺序编号完全一致。
func TestQuestionNumbering(t *testing.T) {
	l := Layout{
		Version: 2, Title: "语文测试", RegDigits: 0, Columns: 2,
		Questions: []QuestionSpec{
			{Kind: KindChoice, Options: 4, Score: 3},                  // 自动 → 1
			{Kind: KindChoice, Options: 4, Score: 3},                  // 自动 → 2
			{Kind: KindChoice, Options: 4, Score: 3, Number: 6},       // 自定义 6
			{Kind: KindMultiple, Options: 4, Score: 4, Number: 11},    // 多选单独设题号 → 11
			{Kind: KindMultiple, Options: 4, Score: 4},                // 自动接续 → 12
			{Kind: KindJudge, Score: 2, Number: 15},                   // 自定义 15
		},
		Subjectives: []SubjectiveSpec{
			{Kind: KindFillBlank, Score: 5},
			{Kind: KindSubjective, Score: 10},
		},
	}
	want := []int{1, 2, 6, 11, 12, 15}
	for i, w := range want {
		if got := l.QuestionNumber(i); got != w {
			t.Fatalf("第 %d 道客观题卷面题号 = %d,期望 %d", i+1, got, w)
		}
	}
	if b := l.SubjectiveBase(); b != 15 {
		t.Fatalf("主观题题号基数 = %d,期望 15(最大客观题号)", b)
	}
	for gi, w := range []int{16, 17} {
		if got := l.SubjectiveNumber(gi); got != w {
			t.Fatalf("第 %d 道主观题卷面题号 = %d,期望 %d", gi+1, got, w)
		}
	}
	sheet, err := l.Build()
	if err != nil {
		t.Fatalf("带自定义题号的版式应能出卡: %v", err)
	}
	if sheet.Layout.Questions[2].Number != 6 {
		t.Fatalf("规范化后自定义题号丢失:%+v", sheet.Layout.Questions[2])
	}
	svg := string(RenderSVG(sheet, nil))
	for _, wantNum := range []string{">6</text>", ">11</text>", ">12</text>", ">15</text>", ">16. "} {
		if !strings.Contains(svg, wantNum) {
			t.Fatalf("卡面 SVG 缺少卷面题号 %q", wantNum)
		}
	}
}

// 自动编号跳过其它题已占用的自定义题号:自动题之间、自动题与自定义题都不撞号。
func TestQuestionNumberingSkipsTaken(t *testing.T) {
	l := Layout{
		Version: 2, Title: "T", RegDigits: 0, Columns: 2,
		Questions: []QuestionSpec{
			{Kind: KindChoice, Options: 4},                  // 自动 → 1
			{Kind: KindChoice, Options: 4},                  // 自动:2 已被占用 → 3
			{Kind: KindChoice, Options: 4, Number: 2},       // 自定义 → 2
		},
	}
	got := []int{l.QuestionNumber(0), l.QuestionNumber(1), l.QuestionNumber(2)}
	want := []int{1, 3, 2}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("卷面题号 = %v,期望 %v", got, want)
		}
	}
	if _, err := l.Build(); err != nil {
		t.Fatalf("自动跳过已占用题号后应无撞号: %v", err)
	}
}

// 自动题号也记入占用:自定义题号把计数拨回 1 时不得与前面已分配的自动题号撞号。
// ([auto, custom 1, auto] 旧算法得 [2,1,2],Validate 会直接拒绝建考/预览);
// 错题重练抽取子集([auto, custom 1, auto])同样是合法输入。
func TestQuestionNumberingAutoTaken(t *testing.T) {
	l := Layout{
		Version: 2, Title: "T", RegDigits: 0, Columns: 2,
		Questions: []QuestionSpec{
			{Kind: KindChoice, Options: 4},
			{Kind: KindChoice, Options: 4, Number: 1},
			{Kind: KindChoice, Options: 4},
		},
	}
	got := []int{l.QuestionNumber(0), l.QuestionNumber(1), l.QuestionNumber(2)}
	want := []int{2, 1, 3}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("[auto,1,auto] 卷面题号 = %v,期望 %v", got, want)
		}
	}
	if _, err := l.Build(); err != nil {
		t.Fatalf("[auto,1,auto] 不应因撞号被拒绝: %v", err)
	}

	// 原卷 [auto, 1, 3, auto] 显示 [2,1,3,4];错题抽取位置 1/2/4 得子集
	// [auto, 1, auto],重新计算应得 [2,1,3](不撞号,练习卡可正常生成)。
	full := Layout{
		Version: 2, Title: "T", RegDigits: 0, Columns: 2,
		Questions: []QuestionSpec{
			{Kind: KindChoice, Options: 4},
			{Kind: KindChoice, Options: 4, Number: 1},
			{Kind: KindChoice, Options: 4, Number: 3},
			{Kind: KindChoice, Options: 4},
		},
	}
	fullWant := []int{2, 1, 3, 4}
	for i, w := range fullWant {
		if got := full.QuestionNumber(i); got != w {
			t.Fatalf("原卷第 %d 题卷面题号 = %d,期望 %d", i+1, got, w)
		}
	}
	sub := Layout{
		Version: 2, Title: "练习卡", RegDigits: 0, Columns: 2,
		Questions: []QuestionSpec{full.Questions[0], full.Questions[1], full.Questions[3]},
	}
	subGot := []int{sub.QuestionNumber(0), sub.QuestionNumber(1), sub.QuestionNumber(2)}
	subWant := []int{2, 1, 3}
	for i := range subWant {
		if subGot[i] != subWant[i] {
			t.Fatalf("错题子集卷面题号 = %v,期望 %v", subGot, subWant)
		}
	}
	if _, err := sub.Build(); err != nil {
		t.Fatalf("错题子集不应因撞号被拒绝: %v", err)
	}
}

// 自定义题号非法(越界/重复)在校验阶段拦下,报错信息指明冲突。
func TestQuestionNumberingValidation(t *testing.T) {
	cases := []struct {
		name string
		qs   []QuestionSpec
		want string
	}{
		{"自定义题号越界", []QuestionSpec{
			{Kind: KindChoice, Options: 4, Number: 1000},
		}, "不合法"},
		{"自定义题号重复", []QuestionSpec{
			{Kind: KindChoice, Options: 4, Number: 5},
			{Kind: KindMultiple, Options: 4, Number: 5},
		}, "重复"},
		{"自定义题号与前面的自定义撞号", []QuestionSpec{
			{Kind: KindChoice, Options: 4, Number: 8},
			{Kind: KindChoice, Options: 4},
			{Kind: KindChoice, Options: 4, Number: 8},
		}, "重复"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := Layout{Version: 2, Title: "T", RegDigits: 0, Columns: 2, Questions: tc.qs}
			_, err := l.Build()
			if err == nil {
				t.Fatalf("应被拒绝: %+v", tc.qs)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误信息 = %q,期望包含 %q", err.Error(), tc.want)
			}
		})
	}
}

// 有效题号上限:自动接续被过大的自定义题号顶出 3 位上限(>999)时,须在 A 卷校验阶段
// 就明确报错——否则 AB 自动派生会把越界号固化进 B 卷才被 normalize 拒绝(评审 PR#7)。
func TestQuestionNumberingEffectiveUpperBound(t *testing.T) {
	bad := Layout{Version: 2, Title: "T", RegDigits: 0, Columns: 2, Questions: []QuestionSpec{
		{Kind: KindChoice, Options: 4, Number: 999},
		{Kind: KindChoice, Options: 4}, // 自动接续 → 1000(越界)
	}}
	_, err := bad.Build()
	if err == nil || !strings.Contains(err.Error(), "超过 999") {
		t.Fatalf("[999, auto] 应因有效题号 1000 越界被拒,得到 err=%v", err)
	}
	ok := Layout{Version: 2, Title: "T", RegDigits: 0, Columns: 2, Questions: []QuestionSpec{
		{Kind: KindChoice, Options: 4, Number: 998},
		{Kind: KindChoice, Options: 4}, // 自动接续 → 999(上限内)
	}}
	if _, err := ok.Build(); err != nil {
		t.Fatalf("[998, auto] → [998,999] 应合法: %v", err)
	}
	if got := ok.QuestionNumber(1); got != 999 {
		t.Fatalf("[998, auto] 第 2 题卷面题号 = %d,期望 999", got)
	}
}

// 未自定义题号时保持原行为:第 i 题 = i+1,主观题接续 len(Questions)。
func TestQuestionNumberingDefaultUnchanged(t *testing.T) {
	l := DefaultLayout()
	for i := range l.Questions {
		if got := l.QuestionNumber(i); got != i+1 {
			t.Fatalf("默认第 %d 题题号 = %d,期望 %d", i+1, got, i+1)
		}
	}
	base := len(l.Questions)
	if b := l.SubjectiveBase(); b != base {
		t.Fatalf("默认主观题基数 = %d,期望 %d", b, base)
	}
	for gi := range l.Subjectives {
		if got := l.SubjectiveNumber(gi); got != base+gi+1 {
			t.Fatalf("默认第 %d 道主观题题号 = %d,期望 %d", gi+1, got, base+gi+1)
		}
	}
}
