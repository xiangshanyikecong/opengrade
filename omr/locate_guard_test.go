package omr

// 回归:角标定位防误收。
// 实拍里被拍糊的实心涂卡泡会通过旋转无关的 solidSquare 判据(椭圆轴比落在 1.22~1.80);
// 当扫描件四角定位块缺失/被涂改(如卷2 仅剩 1 个完好角标)时,几个挨在一起的实心泡
// 曾自洽出一个"微型四边形"被 calibratedExpect 采纳,rescueTemplate/suckNear 再把它
// 填满 → 单应把一小块涂卡区放大成整页,主观题切片与客观题判读全废。
// 修复:自校准加整页尺度合理性校验 + 定位结果四角跨度兜底,缺角标时宁可报错不出垃圾。

import (
	"encoding/json"
	"testing"

	"github.com/opengrade/opengrade/card"
)

func TestLocatorRejectsBubbleClusterMicroQuad(t *testing.T) {
	const lay = `{"version":2,"title":"数学答题卡","regDigits":8,"regMode":"fill","columns":2,` +
		`"questions":[{"kind":"choice","options":4,"score":2},{"kind":"choice","options":4,"score":2},` +
		`{"kind":"choice","options":4,"score":2},{"kind":"choice","options":4,"score":2}],` +
		`"subjectives":[{"kind":"fillblank","score":5,"heightMM":16},{"kind":"fillblank","score":5,"heightMM":16},` +
		`{"kind":"fillblank","score":5,"heightMM":16}]}`
	var l card.Layout
	if err := json.Unmarshal([]byte(lay), &l); err != nil {
		t.Fatal(err)
	}
	sheet, err := l.Build()
	if err != nil {
		t.Fatal(err)
	}

	// 1700x2338 的画布(与真实翻拍件同量级),只在涂卡区画 6 个相邻实心椭圆斑块(轴比 1.27),
	// 四角没有任何定位方块 —— 模拟"定位块缺损 + 拍糊的涂泡"这种坏扫描件。
	W, H := 1700, 2338
	b := &bitmap{W: W, H: H, D: make([]byte, W*H)}
	fillEllipse := func(cx, cy, ax, ay float64) {
		for y := int(cy - ay - 2); y <= int(cy+ay+2); y++ {
			for x := int(cx - ax - 2); x <= int(cx+ax+2); x++ {
				if x < 0 || y < 0 || x >= W || y >= H {
					continue
				}
				dx, dy := (float64(x)-cx)/ax, (float64(y)-cy)/ay
				if dx*dx+dy*dy <= 1 {
					b.D[y*W+x] = 1
				}
			}
		}
	}
	for _, p := range [][2]float64{{1347, 1918}, {1264, 1923}, {1050, 1941}, {1095, 1967}, {1310, 1979}, {680, 1654}} {
		fillEllipse(p[0], p[1], 14, 11)
	}
	accepted := 0
	shape := shapeCtx{orig: b, ds: 1}
	for _, bl := range connectedBlobs(b) {
		if shape.solidSquare(bl) {
			accepted++
		}
	}
	if accepted < 4 {
		t.Fatalf("合成斑块应能通过 solidSquare(至少 4 个),实际 %d —— 失去了复现前提", accepted)
	}

	if locs, err := findLocators(b, sheet); err == nil {
		t.Fatalf("四角无定位块、仅有挤在一起的涂泡时不得给出定位结果,却返回 %v", locs)
	}
}
