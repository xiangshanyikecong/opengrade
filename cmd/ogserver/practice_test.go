package main

// 回归:错题重练从原卷抽取客观题子集时,须固化原卷卷面题号。
// 否则子集重算自动题号可能越界/变号:原卷 Number=[999,1,0] 有效题号 [999,1,2],
// 只抽第 1、3 题时旧行为得子集 [999,0] → 自动接续 1000 触发题号上限校验,练习卡 500。

import (
	"testing"

	"github.com/opengrade/opengrade/card"
)

func TestBuildPracticePreservesOriginalNumbers(t *testing.T) {
	ex := &Exam{
		Layout: card.Layout{
			Version: 2, Title: "原卷", RegDigits: 0, Columns: 2,
			Questions: []card.QuestionSpec{
				{Kind: card.KindChoice, Options: 4, Score: 2, Number: 999},
				{Kind: card.KindChoice, Options: 4, Score: 2, Number: 1},
				{Kind: card.KindChoice, Options: 4, Score: 2},
			},
		},
	}
	if got := []int{ex.Layout.QuestionNumber(0), ex.Layout.QuestionNumber(1), ex.Layout.QuestionNumber(2)}; got[0] != 999 || got[1] != 1 || got[2] != 2 {
		t.Fatalf("原卷有效题号 = %v,期望 [999 1 2]", got)
	}
	res := buildPractice(ex, "错题重练", map[int]bool{1: true, 3: true})
	if len(res.Layout.Questions) != 2 {
		t.Fatalf("应抽出 2 道客观题,得到 %d", len(res.Layout.Questions))
	}
	// 子集固化原卷题号 [999, 2](不再重算成 [999, 1000] 撞上限)
	if res.Layout.Questions[0].Number != 999 || res.Layout.Questions[1].Number != 2 {
		t.Fatalf("练习卡题号 = [%d %d],期望 [999 2]", res.Layout.Questions[0].Number, res.Layout.Questions[1].Number)
	}
	if len(res.Questions) != 2 || res.Questions[0] != 999 || res.Questions[1] != 2 {
		t.Fatalf("原卷题号列表 = %v,期望 [999 2]", res.Questions)
	}
	if _, err := res.Layout.BuildBook(); err != nil {
		t.Fatalf("错题子集应可正常出练习卡: %v", err)
	}
}
