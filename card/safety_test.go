package card

import (
	"fmt"
	"testing"
)

// TestPrintSafeMargins 锁定打印冗余:四角定位块、卷头、页点/卷种点、涂卡圆、
// 题号区、考号码区与主观题作答框全部落在 A4 四周 10mm 安全边距以内。
// 普通激光/喷墨打印机非打印区约 4~6mm(个别下边距 ~10mm),印歪/缩印/裁边时
// 定位角标仍完整可读;扫描倾斜/倒置由 OMR 侧自动矫正(见 omr/rotation_test.go)。
func TestPrintSafeMargins(t *testing.T) {
	l := DefaultLayout()
	l.Variant = "A"
	l.RegMode = RegFillBarcode
	l.Subjectives = append(l.Subjectives,
		SubjectiveSpec{Kind: KindFillBlank, Score: 5, HeightMM: 16, Elective: "选做"},
		SubjectiveSpec{Kind: KindFillBlank, Score: 5, HeightMM: 16, Elective: "选做"},
	)
	book, err := l.BuildBook()
	if err != nil {
		t.Fatal(err)
	}
	const safe = 10.0 // mm
	check := func(page int, name string, x, y, pad float64) {
		if x-pad < safe-1e-9 || y-pad < safe-1e-9 || x+pad > PageWMM-safe+1e-9 || y+pad > PageHMM-safe+1e-9 {
			t.Errorf("第 %d 页 %s 超出 10mm 打印安全边距: (%.2f,%.2f) ±%.2f", page, name, x, y, pad)
		}
	}
	for _, s := range book {
		g, err := s.Layout.geometryFor(s.PageNo, s.PageCount, s.pageSubs)
		if err != nil {
			t.Fatal(err)
		}
		for i, p := range g.locators {
			check(s.PageNo, fmt.Sprintf("定位块%d", i), p.x, p.y, locatorSideMM/2)
		}
		check(s.PageNo, "标题", g.title.x, g.title.y, 3) // 6mm 字号半高
		for i, p := range g.pageDots {
			check(s.PageNo, fmt.Sprintf("页点%d", i), p.x, p.y, pageDotSide/2)
		}
		for i, p := range g.variantDots {
			check(s.PageNo, fmt.Sprintf("卷种点%d", i), p.x, p.y, pageDotSide/2)
		}
		if cg := g.code; cg != nil {
			if cg.frame.x < safe || cg.frame.y < safe ||
				cg.frame.x+cg.frame.w > PageWMM-safe || cg.frame.y+cg.frame.h > PageHMM-safe {
				t.Errorf("第 %d 页考号码区超出安全边距: %+v", s.PageNo, cg.frame)
			}
		}
		for qi, row := range g.choice {
			for oi, p := range row {
				check(s.PageNo, fmt.Sprintf("第%d题选项%d", qi+1, oi), p.x, p.y, choiceRMM)
			}
		}
		for ci, col := range g.reg {
			for d, p := range col {
				check(s.PageNo, fmt.Sprintf("考号第%d位%d", ci+1, d), p.x, p.y, regRMM)
			}
		}
		for _, sg := range g.subjectives {
			if marginX < safe || sg.boxTop < safe || sg.boxTop+sg.boxH > PageHMM-safe {
				t.Errorf("第 %d 页主观题作答框超出安全边距: top=%.1f h=%.1f", s.PageNo, sg.boxTop, sg.boxH)
			}
			if eg := sg.elective; eg != nil {
				for i, p := range eg.points {
					check(s.PageNo, fmt.Sprintf("选做涂点%d", i), p.x, p.y, electiveRMM)
				}
			}
		}
	}
}
