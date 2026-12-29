package main

// 回归:学生全对(无错题)时 wrongQuestions 必须是空数组 [] 而非 null——
// 学生页 showExam 取 d.wrongQuestions.length,JSON null 会在模板里抛
// TypeError,整段成绩单/错题本/答题卡(答卷)详情都渲染不出来(满分学生踩到)。

import (
	"encoding/json"
	"testing"

	"github.com/opengrade/opengrade/card"
	"github.com/opengrade/opengrade/omr"
)

func TestStudentWrongQuestionsNotNullWhenPerfect(t *testing.T) {
	ex := &Exam{
		Layout: card.Layout{
			Version: 2, Title: "T", RegDigits: 0, Columns: 2,
			Questions: []card.QuestionSpec{{Kind: card.KindChoice, Options: 4, Score: 2}},
		},
		ObjectiveKey: []string{"A"},
		Results:      []*omr.Result{{RegNumber: "20260112", RegValid: true, Answers: []string{"A"}}},
	}
	questions, wrongs := buildStudentQuestions(ex, ex.Results[0], 1)
	if len(questions) != 1 || len(wrongs) != 0 {
		t.Fatalf("满分卷应无错题: questions=%d wrongs=%d", len(questions), len(wrongs))
	}
	if wrongs == nil {
		t.Fatal("wrongs 不得为 nil(JSON 会编成 null,前端 d.wrongQuestions.length 抛错,成绩单/错题本全部渲染失败)")
	}
	b, err := json.Marshal(map[string]any{"wrongQuestions": wrongs})
	if err != nil || string(b) != `{"wrongQuestions":[]}` {
		t.Fatalf("wrongQuestions JSON = %s, 期望 {\"wrongQuestions\":[]}(err=%v)", b, err)
	}
}
