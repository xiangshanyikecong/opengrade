package omr_test

// 打印/扫描偏转冗余回归:
//   - 实测校准(含旋转) + 旋转无关的实心方块判定 + 全局四角兜底,支持到 ±45° 倾斜;
//   - 按卡面内容判定 0/90/180/270° 朝向,倒置/横放的扫描件自动转正;
//   - 打印缩放 + 偏转组合下仍能正确判读。

import (
	"image"
	"image/color"
	"math"
	"testing"

	"github.com/opengrade/opengrade/card"
	"github.com/opengrade/opengrade/omr"
)

func shrinkGray(src *image.Gray, k float64) *image.Gray {
	w := int(float64(src.Rect.Dx()) * k)
	h := int(float64(src.Rect.Dy()) * k)
	out := image.NewGray(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			u := (float64(x)+0.5)/k - 0.5
			v := (float64(y)+0.5)/k - 0.5
			out.SetGray(x, y, color.Gray{Y: uint8(omr.SampleBilinear(src, u, v) + 0.5)})
		}
	}
	return out
}

// warpFitGray 把页面按 rotateDeg 旋转、scale 缩放后放入"刚好容下旋转后外接框"的
// 留白扫描帧(四周 margin×页宽 白边),模拟拍摄留白/扫描垫板。
func warpFitGray(src *image.Gray, rotateDeg, scale, margin float64) *image.Gray {
	w, h := src.Rect.Dx(), src.Rect.Dy()
	rad := rotateDeg * math.Pi / 180
	c, s := math.Abs(math.Cos(rad)), math.Abs(math.Sin(rad))
	outW := int(math.Ceil((float64(w)*c+float64(h)*s)*scale + 2*margin*float64(w)))
	outH := int(math.Ceil((float64(w)*s+float64(h)*c)*scale + 2*margin*float64(w)))
	out := image.NewGray(image.Rect(0, 0, outW, outH))
	for y := 0; y < outH; y++ {
		for x := 0; x < outW; x++ {
			dx := float64(x - outW/2)
			dy := float64(y - outH/2)
			rx := math.Cos(-rad)*dx - math.Sin(-rad)*dy
			ry := math.Sin(-rad)*dx + math.Cos(-rad)*dy
			u := rx/scale + float64(w)/2
			v := ry/scale + float64(h)/2
			out.SetGray(x, y, color.Gray{Y: uint8(omr.SampleBilinear(src, u, v) + 0.5)})
		}
	}
	return out
}

func TestSkewAndOrientationTolerance(t *testing.T) {
	l := card.DefaultLayout()
	sheet, err := l.Build()
	if err != nil {
		t.Fatal(err)
	}
	f := card.Filling{Reg: []int{2, 0, 2, 5, 0, 7, 1, 3}}
	for qi, opts := range sheet.Choice {
		letters := card.OptionLetters(sheet.ChoiceKinds[qi], len(opts))
		switch sheet.ChoiceKinds[qi] {
		case card.KindJudge:
			f.Answers = append(f.Answers, []string{"T", "F"}[qi%2])
		case card.KindMultiple:
			f.Answers = append(f.Answers, letters[0]+letters[1])
		default:
			f.Answers = append(f.Answers, letters[qi%len(letters)])
		}
	}
	// 半分辨率(≈150DPI)基准图:覆盖低分辨率扫描,也让旋转重采样测试保持轻量
	base := shrinkGray(card.RenderPNG(sheet, &f).ToGray(), 0.5)

	cases := []struct {
		name             string
		deg, scale, marg float64
	}{
		{"轻微偏转 4°", 4, 1, 0.05},
		{"偏转 10°", 10, 1, 0.05},
		{"偏转 -15°", -15, 1, 0.05},
		{"偏转 20°", 20, 1, 0.05},
		{"偏转 30°", 30, 1, 0.05},
		{"偏转 45°", 45, 1, 0.05},
		{"打印缩放85%+偏转8°", 8, 0.85, 0.05},
		{"扫描倒置180°", 180, 1, 0.05},
		{"扫描横放90°", 90, 1, 0.05},
		{"扫描横放270°", 270, 1, 0.05},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			img := warpFitGray(base, tc.deg, tc.scale, tc.marg)
			res, _, err := omr.Read(sheet, img, omr.Options{})
			if err != nil {
				t.Fatalf("读卡失败: %v", err)
			}
			if res.RegNumber != "20250713" || !res.RegValid {
				t.Fatalf("考号 = %q valid=%v", res.RegNumber, res.RegValid)
			}
			if len(res.Answers) != len(f.Answers) {
				t.Fatalf("客观题判读 %d 题,期望 %d", len(res.Answers), len(f.Answers))
			}
			for qi, want := range f.Answers {
				if res.Answers[qi] != want {
					t.Fatalf("第 %d 题 = %q,期望 %q", qi+1, res.Answers[qi], want)
				}
			}
		})
	}
}
