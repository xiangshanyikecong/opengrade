package card

import (
	"fmt"
	"testing"
)

// TestPrintSafeMargins 锁定打印冗余:四角定位块、卷头、涂卡圆、题号区、考号码区与
// 主观题作答框全部落在 A4 四周 10mm 安全边距以内;页点/卷种点保持历史 y=11mm
// (上缘 9.7mm)以兼容已打印旧 AB 卡补传,仍远大于常见 4~6mm 打印机非打印区。
// 扫描倾斜/倒置由 OMR 侧自动矫正(见 omr/rotation_test.go)。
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
	const (
		safe    = 10.0 // mm:主要元素安全边距
		markMin = 9.5  // mm:页点/卷种点历史点位(中心 11mm,边长 2.6mm → 上缘 9.7mm)
	)
	check := func(page int, name string, x, y, pad, lo float64) {
		if x-pad < lo-1e-9 || y-pad < lo-1e-9 || x+pad > PageWMM-lo+1e-9 || y+pad > PageHMM-lo+1e-9 {
			t.Errorf("第 %d 页 %s 超出 %.1fmm 安全边距: (%.2f,%.2f) ±%.2f", page, name, lo, x, y, pad)
		}
	}
	for _, s := range book {
		g, err := s.Layout.geometryFor(s.PageNo, s.PageCount, s.pageSubs)
		if err != nil {
			t.Fatal(err)
		}
		for i, p := range g.locators {
			check(s.PageNo, fmt.Sprintf("定位块%d", i), p.x, p.y, locatorSideMM/2, safe)
		}
		check(s.PageNo, "标题", g.title.x, g.title.y, 3, safe) // 6mm 字号半高
		for i, p := range g.pageDots {
			check(s.PageNo, fmt.Sprintf("页点%d", i), p.x, p.y, pageDotSide/2, markMin)
		}
		for i, p := range g.variantDots {
			check(s.PageNo, fmt.Sprintf("卷种点%d", i), p.x, p.y, pageDotSide/2, markMin)
		}
		if cg := g.code; cg != nil {
			if cg.frame.x < safe || cg.frame.y < safe ||
				cg.frame.x+cg.frame.w > PageWMM-safe || cg.frame.y+cg.frame.h > PageHMM-safe {
				t.Errorf("第 %d 页考号码区超出安全边距: %+v", s.PageNo, cg.frame)
			}
		}
		for qi, row := range g.choice {
			for oi, p := range row {
				check(s.PageNo, fmt.Sprintf("第%d题选项%d", qi+1, oi), p.x, p.y, choiceRMM, safe)
			}
		}
		for ci, col := range g.reg {
			for d, p := range col {
				check(s.PageNo, fmt.Sprintf("考号第%d位%d", ci+1, d), p.x, p.y, regRMM, safe)
			}
		}
		for _, sg := range g.subjectives {
			if marginX < safe || sg.boxTop < safe || sg.boxTop+sg.boxH > PageHMM-safe {
				t.Errorf("第 %d 页主观题作答框超出安全边距: top=%.1f h=%.1f", s.PageNo, sg.boxTop, sg.boxH)
			}
			if eg := sg.elective; eg != nil {
				for i, p := range eg.points {
					check(s.PageNo, fmt.Sprintf("选做涂点%d", i), p.x, p.y, electiveRMM, safe)
				}
			}
		}
	}
}
