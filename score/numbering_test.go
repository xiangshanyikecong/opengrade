package score

import (
	"testing"

	"github.com/opengrade/opengrade/card"
	"github.com/opengrade/opengrade/omr"
)

// 自定义题号:QuestionStat.Number 给出卷面题号(客观/主观同口径),Index 仍是位序
// (判分列索引/查表不受影响);未自定义时 Number 保持 0(与原 JSON 兼容)。
func TestQuestionStatDisplayNumber(t *testing.T) {
	questions := []card.QuestionSpec{
		{Kind: card.KindChoice, Options: 4, Score: 2, Number: 6},   // 位序 1,卷面 6
		{Kind: card.KindChoice, Options: 4, Score: 2},               // 位序 2,自动接续 → 7
		{Kind: card.KindMultiple, Options: 4, Score: 4, Number: 11}, // 位序 3,卷面 11
	}
	subjectives := []card.SubjectiveSpec{{Kind: card.KindSubjective, Score: 10}}
	results := []*omr.Result{
		{RegNumber: "001", RegValid: true, Answers: []string{"A", "B", "AC"}}, // 客观 2+2+4=8
		{RegNumber: "002", RegValid: true, Answers: []string{"B", "B", "AB"}}, // 客观 0+2+0=2
	}
	grades := map[string]Grade{
		GradeKey(1, 1): {Score: 9, Mark: "check", Graded: true},
		GradeKey(2, 1): {Score: 7, Mark: "check", Graded: true},
	}
	rep := Merge(questions, []string{"A", "B", "AC"}, results, subjectives, grades, nil)
	wantObj := []int{6, 7, 11}
	for qi, w := range wantObj {
		st := rep.PerQuestion[qi]
		if st.Index != qi+1 {
			t.Fatalf("第 %d 题位序 Index = %d,期望 %d(内部位序不可变)", qi+1, st.Index, qi+1)
		}
		if st.Number != w {
			t.Fatalf("第 %d 题卷面题号 Number = %d,期望 %d", qi+1, st.Number, w)
		}
	}
	// 主观题:位序 4,卷面题号接在最大客观题号(11)之后 = 12
	sub := rep.PerQuestion[len(rep.PerQuestion)-1]
	if sub.Index != 4 || sub.Number != 12 {
		t.Fatalf("主观题统计 Index/Number = %d/%d,期望 4/12", sub.Index, sub.Number)
	}
	// 判分仍按位序对齐:总分 = 客观 + 主观
	if rep.Students[0].Score != 17 || rep.Students[1].Score != 9 {
		t.Fatalf("总分 = %v/%v,期望 17/9", rep.Students[0].Score, rep.Students[1].Score)
	}
}

// 未自定义题号时不填 Number,JSON 输出与原口径完全一致。
func TestQuestionStatNumberOmittedByDefault(t *testing.T) {
	questions := []card.QuestionSpec{{Kind: card.KindChoice, Options: 4, Score: 2}}
	results := []*omr.Result{{RegNumber: "001", RegValid: true, Answers: []string{"A"}}}
	rep := Merge(questions, []string{"A"}, results, []card.SubjectiveSpec{{Kind: card.KindSubjective, Score: 10}}, nil, nil)
	for _, st := range rep.PerQuestion {
		if st.Number != 0 {
			t.Fatalf("默认编号不应填 Number: %+v", st)
		}
	}
}
