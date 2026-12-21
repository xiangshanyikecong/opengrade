package omr

// 打印/扫描偏转冗余:
//   - shapeCtx.solidSquare: 原图尺度的旋转无关实心方块判定(替代只认轴对齐的方角/实心度闸门),
//     让旋转倾斜扫描的定位角标同样能被连通域闸门与比例校准识别,且不误收实心涂卡圆;
//   - matchQuadGlobal: 不依赖象限先验的全局四角相似匹配(旋转大到角标跨象限时的兜底);
//   - orientLocators: 四角方块彼此同构,按各页共享的身份区特征(涂卡圆/考号码区/卷头标题/
//     页点卷种点)给 0/90/180/270° 四种循环排布打分,自动转正扫描倒置或横放的答题卡。
//     只用身份区(不用主观题框):多页卡续页与首页题框不同,统一按 book[0] 矫正时不能误判。

import (
	"image"
	"math"
	"strings"

	"github.com/opengrade/opengrade/card"
)

// shapeCtx 把降采样(裁剪后)坐标上的连通域映射回原图尺度做形状复核。
// 降采样后小实心圆的半径量化误差可达 ±10%(圆/方径向比失真),原图尺度下
// 正方形(理论 √2≈1.414)与实心圆(≈1.0)才分得开。
type shapeCtx struct {
	orig       *bitmap
	ds, ox, oy int
}

// solidSquare 旋转无关的"实心方块"判定(bl 位于降采样裁剪图坐标系):
//   - 中心必为墨,包围盒填充率不低于旋转方块理论下界(45°≈0.5,留噪声余量 0.42);
//   - 自质心向 24 个方向实测原图尺度连续墨迹边界半径,最大/最小比须落在 [1.22, 1.80]:
//     正方形任意旋转后理论 √2≈1.414(边缘抗锯齿/啃角后略有浮动),
//     实心圆(涂卡圆)≈1.0~1.1,长条/文字/空心环中心无墨或比值不符。
func (sc shapeCtx) solidSquare(bl blob) bool {
	w, h := bl.w(), bl.h()
	if w < 4 || h < 4 {
		return false
	}
	if float64(bl.area)/float64(w*h) < 0.42 {
		return false
	}
	if sc.orig == nil || sc.ds < 1 {
		return false
	}
	b := sc.orig
	cx := (bl.cx()+float64(sc.ox))*float64(sc.ds) + float64(sc.ds)/2
	cy := (bl.cy()+float64(sc.oy))*float64(sc.ds) + float64(sc.ds)/2
	ix, iy := int(math.Round(cx)), int(math.Round(cy))
	if ix < 1 || iy < 1 || ix >= b.W-1 || iy >= b.H-1 || b.D[iy*b.W+ix] != 1 {
		return false
	}
	// 在原图尺度用"过中心横/竖墨迹范围"校正中心(中心对称形状弦中点归中,迭代 2 轮):
	// 降采样质心映射到原图有 ≤ds/2 偏差,半径 ~15px 的小圆上就能造成 10% 级半径比失真。
	maxWalk := int(0.75*math.Hypot(float64(w), float64(h))*float64(sc.ds)) + 3
	walk := func(x0, y0, dx, dy int) int {
		n := 0
		x, y := x0, y0
		for n < maxWalk {
			x += dx
			y += dy
			if x < 0 || y < 0 || x >= b.W || y >= b.H || b.D[y*b.W+x] == 0 {
				break
			}
			n++
		}
		return n
	}
	fcx, fcy := float64(ix), float64(iy)
	for pass := 0; pass < 2; pass++ {
		ix, iy = int(math.Round(fcx)), int(math.Round(fcy))
		if ix < 1 || iy < 1 || ix >= b.W-1 || iy >= b.H-1 || b.D[iy*b.W+ix] != 1 {
			break
		}
		l, r := walk(ix, iy, -1, 0), walk(ix, iy, 1, 0)
		u, dn := walk(ix, iy, 0, -1), walk(ix, iy, 0, 1)
		fcx = float64(ix) + float64(r-l)/2
		fcy = float64(iy) + float64(dn-u)/2
	}
	cx, cy = fcx, fcy
	const rays = 24
	minR, maxR := math.MaxFloat64, 0.0
	limit := (0.5*math.Hypot(float64(w), float64(h)) + 4) * float64(sc.ds)
	for i := 0; i < rays; i++ {
		ang := 2 * math.Pi * float64(i) / rays
		dx, dy := math.Cos(ang), math.Sin(ang)
		lastInk := 0.0
		whiteRun := 0
		for r := 1.0; ; r += 1.0 {
			if r > limit {
				return false // 边界失控:不是孤立实心块
			}
			x := int(math.Round(cx + dx*r))
			y := int(math.Round(cy + dy*r))
			if x < 0 || y < 0 || x >= b.W || y >= b.H {
				break
			}
			if b.D[y*b.W+x] == 1 {
				whiteRun = 0
				lastInk = r
			} else {
				whiteRun++
				if whiteRun >= 3 { // 连续 3px 白隙才算越出边界(容忍边缘噪点)
					break
				}
			}
		}
		if lastInk < 1.0 {
			return false
		}
		if lastInk < minR {
			minR = lastInk
		}
		if lastInk > maxR {
			maxR = lastInk
		}
	}
	if minR <= 0 {
		return false
	}
	ratio := maxR / minR
	return ratio >= 1.22 && ratio <= 1.80
}

// matchQuadGlobal 全局四角标几何匹配(旋转到角标跨象限 / 朝向不明的兜底):
// 在全部"实心方块"候选里找与版面四角 Locator 矩形相似的 4 点组(允许 3 点 + 预测补足),
// 不依赖象限先验。找到后写回 have/best(位置为裁剪后原图尺度网格,同 runGates 约定);
// 朝向歧义留给返回前的 orientLocators 按版面内容判分解决。
func matchQuadGlobal(blobs []blob, small *bitmap, sheet *card.Sheet, ds int, shape shapeCtx, have *[4]bool, best *[4]locatorCand, banned [][2]float64) bool {
	lo := 0.008 * float64(min(small.W, small.H))
	hi := 0.12 * float64(min(small.W, small.H))
	var cands []blob
	for _, bl := range blobs {
		w, h := bl.w(), bl.h()
		if float64(w) < lo || float64(w) > hi || float64(h) < lo || float64(h) > hi {
			continue
		}
		asp := float64(w) / float64(h)
		if asp < 0.60 || asp > 1.67 {
			continue
		}
		if !((float64(bl.area)/float64(w*h) >= 0.80 && squareCorners(small, bl)) || shape.solidSquare(bl)) {
			continue
		}
		if isBanned(banned, int(bl.cx()), int(bl.cy()), float64(w+h)/2) {
			continue
		}
		cands = append(cands, bl)
	}
	if len(cands) < 3 {
		return false
	}
	type pt struct{ x, y float64 }
	var S [4]pt
	for q := 0; q < 4; q++ {
		S[q] = pt{float64(sheet.Locators[q].X), float64(sheet.Locators[q].Y)}
	}
	tol := 0.04 * float64(small.W) // 相似变换不含透视,留 2.5% 级透视/噪声余量
	bestMatched, bestRes := 0, math.MaxFloat64
	var bestPts [4]pt
	found := false
	for _, c := range cands {
		for _, d := range cands {
			if d == c {
				continue
			}
			vix, viy := d.cx()-c.cx(), d.cy()-c.cy()
			if math.Hypot(vix, viy) < 1 {
				continue
			}
			for q := 0; q < 4; q++ {
				for i := 0; i < 4; i++ {
					if i == q {
						continue
					}
					vsx, vsy := S[i].x-S[q].x, S[i].y-S[q].y
					den := vsx*vsx + vsy*vsy
					a := (vix*vsx + viy*vsy) / den  // k·cosθ(小图像素 / 300DPI 版面像素)
					bb := (viy*vsx - vix*vsy) / den // k·sinθ
					k := math.Hypot(a, bb)
					if k < 0.08 || k > 1.6 {
						continue
					}
					var pts [4]pt
					for j := 0; j < 4; j++ {
						dx, dy := S[j].x-S[q].x, S[j].y-S[q].y
						pts[j] = pt{c.cx() + a*dx - bb*dy, c.cy() + bb*dx + a*dy}
					}
					matched, res := 0, 0.0
					for j := 0; j < 4; j++ {
						md := tol
						for _, o := range cands {
							if dd := math.Hypot(o.cx()-pts[j].x, o.cy()-pts[j].y); dd < md {
								md = dd
							}
						}
						if md < tol {
							matched++
							res += md
						}
					}
					if matched < 3 {
						continue
					}
					if matched > bestMatched || (matched == bestMatched && res < bestRes) {
						bestMatched, bestRes, bestPts, found = matched, res, pts, true
					}
				}
			}
		}
	}
	if !found || bestMatched < 4 {
		// 只接受 4 角全部实测命中的完整几何:仅 3 角时"相似预测当实测"会被透视残差拉偏,
		// 缺角仍交给既有模板/吸附/三仿射推算(它们按已有角标拟合更准)。
		return false
	}
	for q := 0; q < 4; q++ {
		best[q] = locatorCand{
			pt:  image.Point{X: int(math.Round(bestPts[q].x)) * ds, Y: int(math.Round(bestPts[q].y)) * ds},
			val: -1,
		}
		have[q] = true
	}
	return true
}

// orientationScore 按版面**共享身份区**给"版面→原图"单应打分(0~1):
// 正确朝向时涂卡圆印圈/填涂、考号码区、卷头标题文字、页点/卷种点都落在预测位置;
// 错转 90/180/270° 时这些位置大多空白或错位。只做点采样,不重采样整页。
// 卷种/页点不假定与模板同卷种(单页流程先用 book[0] 矫正再识别卷种),改按"该处是否有真实
// 印刷标记(实心或空心环)"计分,空白不得分,以免 B 卡配 A 模板时被反向扣分、错转甩到空白蒙分。
// 不使用主观题作答框:多页卡第 2+ 页题框与第 1 页不同,而多页归组统一用 book[0] 矫正,
// 用第 1 页题框给续页定向会把正放续页误翻。
func orientationScore(sheet *card.Sheet, bin *bitmap, h Homography) float64 {
	ink := func(x, y, rad int) bool {
		x0, x1 := max(0, x-rad), min(bin.W-1, x+rad)
		y0, y1 := max(0, y-rad), min(bin.H-1, y+rad)
		for yy := y0; yy <= y1; yy++ {
			for xx := x0; xx <= x1; xx++ {
				if bin.D[yy*bin.W+xx] == 1 {
					return true
				}
			}
		}
		return false
	}
	probes, hits := 0, 0
	bubble := func(p image.Point, r int) {
		cx, cy := h.Apply(float64(p.X), float64(p.Y))
		if cx < -80 || cy < -80 || cx > float64(bin.W)+80 || cy > float64(bin.H)+80 {
			return
		}
		probes++
		ix, iy := int(math.Round(cx)), int(math.Round(cy))
		rad := max(2, int(0.30*float64(r))) // 单应/定位误差容忍
		if ink(ix, iy, rad) {
			hits++
			return
		}
		// 空心泡:在理论半径 r 的四个映射方向上找印刷圆环
		rx, ry := h.Apply(float64(p.X+r), float64(p.Y))
		dx, dy := rx-cx, ry-cy
		for _, v := range [4][2]float64{{dx, dy}, {-dy, dx}, {-dx, -dy}, {dy, -dx}} {
			if ink(int(math.Round(cx+v[0])), int(math.Round(cy+v[1])), 2) {
				hits++
				return
			}
		}
	}
	for _, row := range sheet.Choice {
		for _, p := range row {
			bubble(p, sheet.ChoiceR)
		}
	}
	if sheet.Layout.RegHasFill() {
		for _, col := range sheet.Reg {
			for _, p := range col {
				bubble(p, sheet.RegR)
			}
		}
	}
	for _, row := range sheet.Electives {
		for _, p := range row.Points {
			bubble(p, row.R)
		}
	}
	// 卷头标题:文字沿中线上方一带(各页/各卷种共享;纯主观题对称版式也靠它区分正倒)
	// 标题为空时不采样(空带无墨,正倒都会假命中,反而干扰卷种点等可靠特征的判别)
	if strings.TrimSpace(sheet.Layout.Title) != "" && sheet.Title != (image.Point{}) {
		tx := sheet.Title.X
		step := max(8, int(0.055*float64(sheet.Wpx)))
		for dx := -int(0.22 * float64(sheet.Wpx)); dx <= int(0.22*float64(sheet.Wpx)); dx += step {
			// 在预测标题中心左右取 9 个采样点(上下各偏移半字高),有字即命中
			hit := false
			for _, dy := range []int{0, -int(0.02 * float64(sheet.Hpx)), int(0.02 * float64(sheet.Hpx))} {
				cx, cy := h.Apply(float64(tx+dx), float64(sheet.Title.Y+dy))
				if cx < 0 || cy < 0 || cx >= float64(bin.W) || cy >= float64(bin.H) {
					continue
				}
				if ink(int(math.Round(cx)), int(math.Round(cy)), 4) {
					hit = true
					break
				}
			}
			probes++
			if hit {
				hits++
			}
		}
	}
	// 页点/卷种点定向:只按"该位置是否存在合法印刷标记"打分,不预设卷种或页号。
	//   实心 = 中心密墨;空心 = 中心留白但外圈有描边墨;空白 = 两者皆无。
	// 空白既不算实心也不算空心——修复"把甩到空白处的探针当成空心命中"。
	// 不绑定模板 Variant/页号:A 模板定向 B 卡(单页流程先用 book[0] 矫正再识别卷种)
	// 时明暗相反也不会把正确朝向压到 0 分,而错转 90/180/270° 会把点探针甩到纸外空白而丢分。
	coreFill := func(cx, cy float64, rad int) float64 {
		if rad < 1 {
			rad = 1
		}
		n, d := 0, 0
		for yy := int(cy) - rad; yy <= int(cy)+rad; yy++ {
			for xx := int(cx) - rad; xx <= int(cx)+rad; xx++ {
				if xx < 0 || yy < 0 || xx >= bin.W || yy >= bin.H {
					continue
				}
				dx, dy := float64(xx-int(cx)), float64(yy-int(cy))
				if dx*dx+dy*dy > float64(rad*rad) {
					continue
				}
				d++
				if bin.D[yy*bin.W+xx] == 1 {
					n++
				}
			}
		}
		if d == 0 {
			return 0
		}
		return float64(n) / float64(d)
	}
	rimInk := func(cx, cy float64, r0, r1 int) bool {
		if r1 < 2 {
			r1 = 2
		}
		if r0 < 1 {
			r0 = 1
		}
		n, d := 0, 0
		for yy := int(cy) - r1; yy <= int(cy)+r1; yy++ {
			for xx := int(cx) - r1; xx <= int(cx)+r1; xx++ {
				if xx < 0 || yy < 0 || xx >= bin.W || yy >= bin.H {
					continue
				}
				dd := math.Hypot(float64(xx)-cx, float64(yy)-cy)
				if dd < float64(r0) || dd > float64(r1) {
					continue
				}
				d++
				if bin.D[yy*bin.W+xx] == 1 {
					n++
				}
			}
		}
		return d > 0 && float64(n)/float64(d) >= 0.10 // 有足够描边墨才算空心环真实存在
	}
	dotGroup := func(dots []image.Point, rBase int) {
		for _, p := range dots {
			cx, cy := h.Apply(float64(p.X), float64(p.Y))
			if cx < -20 || cy < -20 || cx >= float64(bin.W)+20 || cy >= float64(bin.H)+20 {
				continue
			}
			// 图像尺度半径:沿版面 x 方向映射 rBase,取投影长度(自动吸收缩放)
			sx, sy := h.Apply(float64(p.X+rBase), float64(p.Y))
			rImg := math.Hypot(sx-cx, sy-cy)
			if rImg < 2 {
				rImg = 2
			}
			probes++
			if coreFill(cx, cy, int(0.55*rImg)) >= 0.5 {
				hits++ // 实心标记
			} else if rimInk(cx, cy, int(0.7*rImg), int(1.35*rImg)) {
				hits++ // 空心环标记
			}
		}
	}
	if len(sheet.VariantDots) == 2 {
		dotGroup(sheet.VariantDots, max(4, sheet.PageDotR))
	}
	dotGroup(sheet.PageDots, max(4, sheet.PageDotR))
	// 考号码区(条码/二维码):内部满墨/半满墨
	if sheet.RegCode != (image.Rectangle{}) {
		for gy := 1; gy <= 3; gy++ {
			for gx := 1; gx <= 3; gx++ {
				x := sheet.RegCode.Min.X + gx*sheet.RegCode.Dx()/4
				y := sheet.RegCode.Min.Y + gy*sheet.RegCode.Dy()/4
				cx, cy := h.Apply(float64(x), float64(y))
				if cx < 0 || cy < 0 || cx >= float64(bin.W) || cy >= float64(bin.H) {
					continue
				}
				probes++
				if ink(int(math.Round(cx)), int(math.Round(cy)), 2) {
					hits++
				}
			}
		}
	}
	if probes == 0 {
		return 0
	}
	return float64(hits) / float64(probes)
}

// orientLocators 在 4 种循环排布(0/90/180/270°)里按版面内容打分选出正确朝向。
// pts 按 sheet 角标顺序 TL,TR,BL,BR(原图坐标);找不出更好朝向时原样返回。
func orientLocators(sheet *card.Sheet, bin *bitmap, pts [4]image.Point) [4]image.Point {
	// 物理顺时针环:TL,TR,BR,BL
	ring := [4]image.Point{pts[0], pts[1], pts[3], pts[2]}
	bestScore := -1.0
	var best [4]image.Point
	for c := 0; c < 4; c++ {
		perm := [4]image.Point{ring[c], ring[(c+1)%4], ring[(c+3)%4], ring[(c+2)%4]}
		h, err := FitHomography(sheet.Locators[:], perm[:])
		if err != nil {
			continue
		}
		if sc := orientationScore(sheet, bin, h); sc > bestScore {
			bestScore, best = sc, perm
		}
	}
	if bestScore < 0 {
		return pts
	}
	return best
}
