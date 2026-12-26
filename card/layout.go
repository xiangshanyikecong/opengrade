// Package card 定义答题卡版式模型与几何约束。
// 它是"出卡(可视化设计器/渲染)"与"读卡(OMR 识别/切片)"共享的同一份几何真源:
// 识别引擎不重新猜测版面,而是直接使用 Layout 编译出的像素坐标,
// 从机制上杜绝传统产品"排版模板与识别逻辑两套代码导致的错位"问题。
//
// 版式格式分两个版本:
//   - v1:M0 引入,仅客观单选题(choiceCount/options/columns);
//   - v2:M1 引入,题型化 questions[](choice/judge/multiple)+ 主观题作答区
//     subjectives[](fillblank/subjective),为切片阅卷提供几何契约。
//     v3 增量(向后兼容):主观题小问拆分 Parts[]、选做题组 Elective(题号区,判分只取所选)。
//
// v1 文件在读取时自动规范化为 v2 内部表示,旧数据不受影响。
package card

import (
	"fmt"
	"image"
	"math"
	"strings"
)

// 页面与元素几何常量(单位:mm,渲染分辨率 300 DPI)。
const (
	PageWMM = 210.0
	PageHMM = 297.0
	DPI     = 300.0
	pxPerMM = DPI / 25.4

	locatorSideMM  = 5.0  // 四角实心方块边长
	locatorInsetMM = 10.0 // 方块左上角距页边距离

	// LocatorSideMM 导出定位角标边长(mm),供 OMR 侧按纸宽推算期望尺寸(拼版切分用)。
	LocatorSideMM = locatorSideMM

	choiceRMM   = 1.7  // 客观题涂卡圆半径
	regRMM      = 1.55 // 考号涂卡圆半径
	electiveRMM = 1.55 // 选做题号区涂点半径(与考号涂点同规格)
	strokeMM    = 0.35 // 涂卡圆描边宽

	headerH    = 72.0 // 卷头高度(客观题区起始 y)
	rowPitchMM = 7.0  // 客观题行距
	optPitchMM = 9.0  // 选项间距
	subLabelH  = 5.0  // 主观题标签行高
	subGapMM   = 3.0  // 主观题区块间距

	marginX       = 14.0 // 版心左右边距
	bottomReserve = 14.0 // 底部预留(下角标 + 页脚)

	pageDotRight = 174.0 // 页点行右缘(mm)
	pageDotPitch = 4.4   // 页点间距(mm)
	pageDotSide  = 2.6   // 页点方块边长(mm)
	pageDotRMM   = 1.05  // 页点判读采样半径(mm,只看方块内部避开边缘)
	// pageMarkY 是页点/卷种点的行中心 y(mm):保持历史 11mm 不变,已打印旧 AB 卡补传时
	// OMR 仍按原点位判读(标题文字单独下移到 13mm,不参与机器采样;点块上缘 9.7mm)。
	pageMarkY = 11.0

	codeFrameX = 150.0 // 考号码区装饰框左缘(mm):姓名框右缘不得越过(留 2mm 间隙)

	variantDotRight = 152.0 // 卷种点右缘(mm):在页点(右缘 174,最多向左铺)左侧,互不挤占
)

// maxParts 一道主观题最多拆分的小问数:逐问得分框每问占 13mm + 2mm 间距,
// 作答区可用宽 182mm(版心 14~196mm),12 问已接近满宽。
const maxParts = 12

// 题型常量。
const (
	KindChoice     = "choice"     // 单选
	KindJudge      = "judge"      // 判断(T/F 两涂点)
	KindMultiple   = "multiple"   // 多选(多涂合法)
	KindFillBlank  = "fillblank"  // 填空(主观切片)
	KindSubjective = "subjective" // 解答(主观切片)
)

// SplitKnowledge 把建考时录入的知识点标签串拆成去重后的标签列表。
// 分隔符兼容中英文顿号/逗号/分号/斜杠与竖线,便于教师随手输入。
func SplitKnowledge(s string) []string {
	if s == "" {
		return nil
	}
	fields := strings.FieldsFunc(s, func(r rune) bool {
		switch r {
		case ',', '，', '、', ';', '；', '/', '|':
			return true
		}
		return false
	})
	seen := map[string]bool{}
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if f == "" || seen[f] {
			continue
		}
		seen[f] = true
		out = append(out, f)
	}
	return out
}

// QuestionSpec 描述一道客观题(涂卡判读)。
type QuestionSpec struct {
	Kind      string  `json:"kind"`                // choice | judge | multiple
	Options   int     `json:"options,omitempty"`   // choice/multiple: 2~6;judge 恒为 2
	Score     float64 `json:"score,omitempty"`     // 分值,缺省 1
	Knowledge string  `json:"knowledge,omitempty"` // 知识点标签(建考可录入,多个用 , / 、 分隔)
	BankID    string  `json:"bankId,omitempty"`    // 来源题库题号(设计器选题带入,建考后回记使用史)
	// Number 是自定义卷面题号(单选/多选/判断可单独设置,如语文卷选择题题号不连续):
	// >0 时卡面与题号展示用它;0/缺省 = 自动接续(上一题题号+1,并跳过其它题已占用的自定义题号),
	// 全未设置时为 1..N(与原顺序编号一致)。
	Number int `json:"number,omitempty"`
	// OptionScores 是多选题逐选项分值(下标 0 = 选项 A):仅在评分方案
	// MultiPartial="weighted" 时用于按所选选项分值占比给部分分;长度不足的
	// 选项按 0 计。缺省时 weighted 退化为 ratio。
	OptionScores []float64 `json:"optionScores,omitempty"`
}

// SubjectivePart 是主观题下的小问(版式 v3):独立给分,阅卷端逐问评分后自动汇总到大题总分。
type SubjectivePart struct {
	Label string  `json:"label,omitempty"` // 小问标签,如 "(1)";缺省按序号显示
	Score float64 `json:"score"`           // 小问满分
}

// SubjectiveSpec 描述一道主观题:页面上是留白作答区,切片后进入人工/AI 阅卷流。
// 拆分小问时(Parts 非空),Score 由各小问分值求和得出(规范化阶段覆盖),作答区仍是
// 一整块(切片按大题裁剪),阅卷端逐小问给分。
// Elective 非空时表示选做题组(版式 v3):组标签相同的题互为"多选一"(如 22、23 二选一),
// 卡面在该组第一道题的标签行右端印题号区涂点,判分只取学生所涂题号。
type SubjectiveSpec struct {
	Kind      string           `json:"kind"`                // fillblank | subjective
	Label     string           `json:"label,omitempty"`     // 题干提示(打印在标签行)
	Score     float64          `json:"score,omitempty"`     // 满分,缺省 fillblank=5、subjective=10;有小问时=小问之和
	HeightMM  float64          `json:"heightMM,omitempty"`  // 作答区高度,缺省 fillblank=16、subjective=42
	Knowledge string           `json:"knowledge,omitempty"` // 知识点标签(建考可录入,多个用 , / 、 分隔)
	Parts     []SubjectivePart `json:"parts,omitempty"`     // 小问拆分(版式 v3):如一道 17 分解答题拆 6+5+6
	Elective  string           `json:"elective,omitempty"`  // 选做组标签(版式 v3):同组互斥,判分只取所涂题号
	BankID    string           `json:"bankId,omitempty"`    // 来源题库题号(设计器选题带入,建考后回记使用史)
}

// 考号通道模式(版式 v3 增量,向后兼容:缺省 "fill")。
const (
	RegFill        = "fill"         // 填涂(默认)
	RegBarcode     = "barcode"      // Code128 条码
	RegQR          = "qr"           // 二维码
	RegFillBarcode = "fill+barcode" // 填涂 + 条码双通道(条码修复涂卡异常)
	RegFillQR      = "fill+qr"      // 填涂 + 二维码双通道
)

// Layout 是开放数据格式的版式定义:JSON 序列化即 .layout.json 文件内容,
// 可由社区自由读写、长期迁移,是"数据不属于厂商"承诺的载体之一。
type Layout struct {
	Version   int    `json:"version"`
	Title     string `json:"title"`
	RegDigits int    `json:"regDigits"`         // 考号位数,0 表示无考号区
	RegMode   string `json:"regMode,omitempty"` // 考号通道:fill(默认)/barcode/qr/fill+barcode/fill+qr
	Variant   string `json:"variant,omitempty"` // 卷种(AB 卷):"" 单卷 | "A" | "B" —— 卡面印卷种点(第 1/2 点实心),OMR 自动识别
	Columns   int    `json:"columns,omitempty"` // 客观题分栏数 1~4,缺省 2

	// v1 专用字段(Version==1 时生效,读取时规范化为 v2)
	ChoiceCount int `json:"choiceCount,omitempty"`
	Options     int `json:"options,omitempty"`

	// v2 字段
	Questions   []QuestionSpec   `json:"questions,omitempty"`
	Subjectives []SubjectiveSpec `json:"subjectives,omitempty"`
	// Scoring 是全卷评分方案(漏选部分分/倒扣/分节等);nil = 传统精确匹配语义。
	Scoring *ScoringScheme `json:"scoring,omitempty"`
}

// RegCodeKind 返回码制("barcode"/"qr"),纯填涂返回 ""。
func (l Layout) RegCodeKind() string {
	switch l.RegMode {
	case RegBarcode, RegFillBarcode:
		return "barcode"
	case RegQR, RegFillQR:
		return "qr"
	default:
		return ""
	}
}

// RegHasFill 报告是否印有考号填涂区。
func (l Layout) RegHasFill() bool {
	return l.RegMode == "" || l.RegMode == RegFill || l.RegMode == RegFillBarcode || l.RegMode == RegFillQR
}

// DefaultLayout 返回 v2 示例版式:20 单选 + 5 判断 + 5 多选 + 2 填空 + 1 解答。
func DefaultLayout() Layout {
	return Layout{
		Version:   2,
		Title:     "OPENGRADE ANSWER SHEET",
		RegDigits: 8,
		Columns:   2,
		Questions: append(
			append(repQuestion(20, QuestionSpec{Kind: KindChoice, Options: 4, Score: 2}),
				repQuestion(5, QuestionSpec{Kind: KindJudge, Score: 2})...),
			repQuestion(5, QuestionSpec{Kind: KindMultiple, Options: 4, Score: 2})...),
		Subjectives: []SubjectiveSpec{
			{Kind: KindFillBlank, Score: 5, HeightMM: 16},
			{Kind: KindFillBlank, Score: 5, HeightMM: 16},
			{Kind: KindSubjective, Score: 10, HeightMM: 42},
		},
	}
}

func repQuestion(n int, q QuestionSpec) []QuestionSpec {
	out := make([]QuestionSpec, n)
	for i := range out {
		out[i] = q
	}
	return out
}

// OptionLetters 返回某客观题的选项标签序列(判读与统分共用的字母契约)。
func OptionLetters(kind string, options int) []string {
	if kind == KindJudge {
		return []string{"T", "F"} // 判断题用 T/F 作选项字母;√/× 待 CJK 字体就绪后启用
	}
	out := make([]string, options)
	for i := range out {
		out[i] = string(rune('A' + i))
	}
	return out
}

// QuestionNumber 返回第 i 道客观题(0-based)的卷面题号:自定义 Number>0 优先,
// 否则自上一题卷面题号 +1 接续,并跳过所有已占用的题号(其它题的自定义题号与
// 先前已分配的自动题号 —— 因此自动题之间、自动题与自定义题都不会撞号,
// AB 卷打乱后同样成立);全未设置时即 1..N(与原编号一致)。
// 用于卡面印刷与各端题号展示;内部判分索引仍是位序。
func (l Layout) QuestionNumber(i int) int {
	if i < 0 || i >= len(l.Questions) {
		return i + 1
	}
	used := make(map[int]bool, len(l.Questions))
	for _, q := range l.Questions {
		if q.Number > 0 {
			used[q.Number] = true
		}
	}
	num := 0
	for k := 0; k <= i; k++ {
		if n := l.Questions[k].Number; n > 0 {
			num = n
		} else {
			num++
			for used[num] {
				num++
			}
			used[num] = true // 已分配的自动题号也计入占用,后续自动题号避开(否则 [auto,1,auto] 得 [2,1,2])
		}
	}
	return num
}

// SubjectiveBase 返回主观题卷面题号的起始基数 = 所有客观题卷面题号的最大值
// (无客观题为 0)。未自定义题号时即 len(Questions),与原「主观题接续客观题编号」一致;
// 自定义题号后主观题接在最大题号之后,避免与客观题撞号。
func (l Layout) SubjectiveBase() int {
	base := 0
	for i := range l.Questions {
		if n := l.QuestionNumber(i); n > base {
			base = n
		}
	}
	return base
}

// SubjectiveNumber 返回第 gi 道主观题(0-based)的卷面题号 = SubjectiveBase()+gi+1。
func (l Layout) SubjectiveNumber(gi int) int { return l.SubjectiveBase() + gi + 1 }

// normalize 把 v1/v2 版式统一为填充了缺省值的 v2 表示。
func (l Layout) normalize() (Layout, error) {
	switch l.Version {
	case 1:
		if l.ChoiceCount < 1 {
			return Layout{}, fmt.Errorf("客观题数量必须 >= 1")
		}
		opts := l.Options
		if opts == 0 {
			opts = 4
		}
		out := Layout{
			Version:   2,
			Title:     l.Title,
			RegDigits: l.RegDigits,
			RegMode:   normalizeRegMode(l.RegMode),
			Variant:   l.Variant,
			Columns:   firstNonZero(l.Columns, 2),
			Questions: repQuestion(l.ChoiceCount, QuestionSpec{Kind: KindChoice, Options: opts, Score: 1}),
		}
		return out, nil
	case 2:
		out := l
		out.Columns = firstNonZero(l.Columns, 2)
		out.RegMode = normalizeRegMode(out.RegMode)
		if len(l.Questions) == 0 && len(l.Subjectives) == 0 {
			return Layout{}, fmt.Errorf("版式为空:至少需要一道客观题或主观题")
		}
		for i := range out.Questions {
			q := &out.Questions[i]
			switch q.Kind {
			case KindJudge:
				q.Options = 2
			case KindChoice, KindMultiple:
				if q.Options == 0 {
					q.Options = 4
				}
			default:
				return Layout{}, fmt.Errorf("第 %d 题题型 %q 不合法(choice/judge/multiple)", i+1, q.Kind)
			}
			if q.Score == 0 {
				q.Score = 1
			}
			if q.Number < 0 || q.Number > 999 {
				return Layout{}, fmt.Errorf("第 %d 题自定义题号 %d 不合法(须在 1~999 之间;0/留空 = 自动编号)", i+1, q.Number)
			}
		}
		for i := range out.Subjectives {
			s := &out.Subjectives[i]
			switch s.Kind {
			case KindFillBlank:
				s.HeightMM = firstNonZeroF(s.HeightMM, 16)
				s.Score = firstNonZeroF(s.Score, 5)
			case KindSubjective:
				s.HeightMM = firstNonZeroF(s.HeightMM, 42)
				s.Score = firstNonZeroF(s.Score, 10)
			default:
				return Layout{}, fmt.Errorf("第 %d 道主观题题型 %q 不合法(fillblank/subjective)", i+1, s.Kind)
			}
			if len(s.Parts) > 0 { // 小问拆分(版式 v3):大题满分 = 小问之和
				if len(s.Parts) > maxParts {
					return Layout{}, fmt.Errorf("第 %d 道主观题拆分了 %d 个小问,最多支持 %d 个(作答区右上角逐问得分框的宽度限制)", i+1, len(s.Parts), maxParts)
				}
				var sum float64
				for pi := range s.Parts {
					if s.Parts[pi].Score <= 0 {
						return Layout{}, fmt.Errorf("第 %d 道主观题第 %d 个小问分值必须 > 0", i+1, pi+1)
					}
					if s.Parts[pi].Label == "" {
						s.Parts[pi].Label = fmt.Sprintf("(%d)", pi+1)
					}
					sum += s.Parts[pi].Score
				}
				s.Score = sum
			}
			s.Elective = strings.TrimSpace(s.Elective)
		}
		// 选做组(版式 v3):同组标签的题互为"多选一"。组必须含 2~4 道题——
		// 少于 2 道不构成选择;多于 4 道题号区在标签行放不下。
		size := map[string]int{}
		order := []string{}
		for i := range out.Subjectives {
			k := out.Subjectives[i].Elective
			if k == "" {
				continue
			}
			if size[k] == 0 {
				order = append(order, k)
			}
			size[k]++
		}
		for _, k := range order {
			if size[k] < 2 {
				return Layout{}, fmt.Errorf("选做组 %q 只有 1 道题:同组至少需要两道题才能互为选做", k)
			}
			if size[k] > 4 {
				return Layout{}, fmt.Errorf("选做组 %q 有 %d 道题,最多支持 4 道(题号区宽度限制)", k, size[k])
			}
		}
		return out, nil
	default:
		return Layout{}, fmt.Errorf("不支持的版式版本 %d(支持 1 与 2)", l.Version)
	}
}

// Validate 校验版式能否在 A4 单页内合规排布。
func (l Layout) Validate() error {
	n, err := l.normalize()
	if err != nil {
		return err
	}
	if n.Columns < 1 || n.Columns > 4 {
		return fmt.Errorf("分栏数必须在 1~4 之间,当前 %d", n.Columns)
	}
	if n.RegDigits < 0 || n.RegDigits > 12 {
		return fmt.Errorf("考号位数必须在 0~12 之间,当前 %d", n.RegDigits)
	}
	switch n.RegMode {
	case RegFill, RegBarcode, RegQR, RegFillBarcode, RegFillQR:
	default:
		return fmt.Errorf("考号通道 %q 不合法(fill/barcode/qr/fill+barcode/fill+qr)", n.RegMode)
	}
	switch n.Variant {
	case "", "A", "B":
	default:
		return fmt.Errorf("卷种 variant %q 不合法(留空 / A / B)", n.Variant)
	}
	if n.RegCodeKind() != "" && n.RegDigits == 0 {
		return fmt.Errorf("考号通道 %s 需要考号位数 > 0", n.RegMode)
	}
	for i, q := range n.Questions {
		if q.Options < 2 || q.Options > 6 {
			return fmt.Errorf("第 %d 题选项数必须在 2~6 之间,当前 %d", i+1, q.Options)
		}
	}
	// 卷面题号唯一性:自定义题号互撞、或与其它题的自动编号撞号都拦下
	seenNum := map[int]int{} // 卷面题号 → 第几题(1-based)
	for i := range n.Questions {
		num := n.QuestionNumber(i)
		// 有效题号(含自动接续结果)同样须 ≤999:显式 Number 的范围校验在 normalize,
		// 这里兜住自动接续被过大的自定义题号顶出 3 位上限(卡面放不下;AB 派生固化也会越界)
		if num > 999 {
			return fmt.Errorf("第 %d 题卷面题号 %d 超过 999(题号最多 3 位:自定义题号过大把后续自动题号顶出范围,请调小)", i+1, num)
		}
		if prev, dup := seenNum[num]; dup {
			return fmt.Errorf("题号 %d 重复:第 %d 题与第 %d 题撞号,请修改自定义题号", num, prev, i+1)
		}
		seenNum[num] = i + 1
	}
	objRows := int(math.Ceil(float64(len(n.Questions)) / float64(n.Columns)))
	maxRows := int(math.Floor((PageHMM - headerH - bottomReserve) / rowPitchMM))
	if objRows > maxRows {
		return fmt.Errorf("客观题量×分栏超出单页容量:每栏最多 %d 行,当前需要 %d 行(可增大分栏数)", maxRows, objRows)
	}
	// 混排分栏宽度校验:按该栏最宽题计算
	colW := (PageWMM - 2*marginX) / float64(n.Columns)
	objRowsF := float64(objRows)
	widest := make([]int, n.Columns)
	for i := range n.Questions {
		col := 0
		if objRowsF > 0 {
			col = i / objRows
		}
		if col < n.Columns {
			widest[col] = max(widest[col], n.Questions[i].Options)
		}
	}
	for col := 0; col < n.Columns; col++ {
		if widest[col] == 0 {
			continue
		}
		contentW := 12 + float64(widest[col]-1)*optPitchMM + 2*choiceRMM
		if contentW+4 > colW {
			return fmt.Errorf("分栏过窄:第 %d 栏最宽题内容 %.1fmm,分栏后仅 %.1fmm", col+1, contentW, colW)
		}
	}
	// 主观题超容量自动分页(每页重印身份区);单题高于一整页可用空间才拦下
	capNext := PageHMM - headerH - bottomReserve
	for i, s := range n.Subjectives {
		if subLabelH+s.HeightMM > capNext {
			return fmt.Errorf("第 %d 道主观题作答区 %.0fmm 超过单页可用 %.0fmm——请缩减该题高度(其余内容会自动分页)", i+1, subLabelH+s.HeightMM, capNext)
		}
	}
	return nil
}

type mmPt struct{ x, y float64 }

// electiveGeom 是一个选做组的题号区几何(mm):印在组内第一道主观题的标签行右端。
// 涂点从右往左排,每个涂点左侧印对应的卷面全局题号;首元素左侧印"题号"前缀。
type electiveGeom struct {
	members []int    // 组内主观题号(1-based,升序)
	labels  []string // 各涂点印刷的卷面全局题号(如 "23")
	points  []mmPt   // 各涂点圆心
	prefix  mmPt     // "题号"前缀文本中心
}

type subGeom struct {
	qNum     mmPt // 题号文本中心(标签行左端)
	boxTop   float64
	boxH     float64
	score    float64
	kind     string
	parts    []SubjectivePart // 小问分值(渲染得分框用;nil = 未拆分)
	elective *electiveGeom    // 非 nil = 本题为某选做组的第一道(题号区印在本题标签行)
}

// codeGeom 是卷头右侧考号码区(mm):条码条带或二维码本体 + 明文数字 + 标签。
type codeGeom struct {
	kind  string    // barcode | qr
	label mmPt      // 顶部标签("考号条码"/"考号二维码")
	frame boxRectMM // 整个码区装饰框
	body  boxRectMM // 条码条带 / 二维码本体(二维码含四周 2 模块静区)
	text  mmPt      // 明文考号数字中心(人工兜底录入用)
}

// geom 是以 mm 为单位的版面几何(SVG 直接使用,转 px 后供 OMR/切片使用)。
type geom struct {
	locators                               [4]mmPt // 中心点,顺序 TL TR BL BR
	title                                  mmPt
	pageDots                               []mmPt // 多页卡的页点中心(第 k 点对应第 k 页,卷头右上一排)
	variantDots                            []mmPt // 卷种点(AB 卷两点:A 卷第 1 点实心,B 卷第 2 点实心)
	regLabel                               mmPt
	nameLabel                              mmPt
	nameBoxX, nameBoxY, nameBoxW, nameBoxH float64
	regRowLbl                              []mmPt
	reg                                    [][]mmPt
	code                                   *codeGeom // 考号码区(纯填涂为 nil)
	choice                                 [][]mmPt  // [题][选项] 圆心
	qNumLbl                                []mmPt
	optLbls                                [][]mmPt // [题][选项] 字母中心
	subjectives                            []subGeom
}

// geometryFor 计算某一页的版面几何(所有标签坐标均为文本包围盒中心)。
// 第 1 页 = 卷头 + 客观题 + 本页主观题;后续页 = 身份卷头 + 本页主观题。
// pageCount > 1 时在卷头右上加一排"页点"(第 k 页实心第 k 点),
// 供 OMR 机器判读页号 —— 按页归组、缺页告警("该生缺第 2 页")依赖它。
func (l Layout) geometryFor(pageNo, pageCount int, pageSubs []int) (geom, error) {
	n, err := l.normalize()
	if err != nil {
		return geom{}, err
	}
	var g geom
	c := locatorInsetMM + locatorSideMM/2
	g.locators = [4]mmPt{{c, c}, {PageWMM - c, c}, {c, PageHMM - c}, {PageWMM - c, PageHMM - c}}
	// 标题/页点/卷种点整体落在 y≥10mm:四周保留 10mm 打印安全边距,
	// 普通打印机(非打印区通常 4~6mm)不会裁到定位块与卷头文字。
	g.title = mmPt{PageWMM / 2, 13}

	// 页点:右缘 174mm,避开页码文字(右缘 190)与码区框(顶 16.5),
	// 距最近定位块 >30mm,不会粘连角标连通域。
	if pageCount > 1 {
		for i := 0; i < pageCount; i++ {
			g.pageDots = append(g.pageDots, mmPt{pageDotRight - float64(pageCount-1-i)*pageDotPitch, pageMarkY})
		}
	}

	// 卷种点(AB 卷):两点,A 卷实心第 1 点、B 卷实心第 2 点;位置在页点行左侧,
	// 与页码文字(右缘 190)/页点(右缘 174)均不重叠,距最近定位块 >30mm。
	if n.Variant == "A" || n.Variant == "B" {
		for i := 0; i < 2; i++ {
			g.variantDots = append(g.variantDots, mmPt{variantDotRight - float64(1-i)*pageDotPitch, pageMarkY})
		}
	}

	if n.RegDigits > 0 {
		g.regLabel = mmPt{26, 18.5}
		for k := 0; k < n.RegDigits; k++ {
			col := make([]mmPt, 10)
			for d := 0; d < 10; d++ {
				col[d] = mmPt{26 + float64(k)*6, 23 + float64(d)*4.2}
			}
			g.reg = append(g.reg, col)
		}
		for d := 0; d < 10; d++ {
			g.regRowLbl = append(g.regRowLbl, mmPt{20.5, 23 + float64(d)*4.2})
		}
		nx := 26 + float64(n.RegDigits)*6 + 10
		g.nameLabel = mmPt{nx + 4, 18.5}
		nameW := 62.0
		// 码区装饰框左缘在 150mm:高位数考号(≥9 位)时姓名框右缘会压进码区,按码区收窄
		if nx+nameW > codeFrameX-2 {
			nameW = codeFrameX - 2 - nx
			if nameW < 20 {
				nameW = 20
			}
		}
		g.nameBoxX, g.nameBoxY, g.nameBoxW, g.nameBoxH = nx, 21, nameW, 13
	} else {
		g.nameLabel = mmPt{26, 18.5}
		g.nameBoxX, g.nameBoxY, g.nameBoxW, g.nameBoxH = 26, 21, 62, 13
	}

	// 考号码区(卷头右侧,条码/二维码通道):姓名框右侧到右边距之间的空闲带
	if kind := n.RegCodeKind(); kind != "" {
		cg := &codeGeom{kind: kind}
		cg.frame = boxRectMM{x: codeFrameX, y: 16.5, w: PageWMM - marginX - codeFrameX, h: 46}
		if kind == "barcode" {
			cg.label = mmPt{cg.frame.x + cg.frame.w/2, 30}
			cg.body = boxRectMM{x: 152, y: 33, w: 42, h: 13}
			cg.text = mmPt{cg.frame.x + cg.frame.w/2, 52.5}
		} else {
			cg.label = mmPt{cg.frame.x + cg.frame.w/2, 19.5}
			cg.body = boxRectMM{x: 155, y: 22, w: 36, h: 36}
			cg.text = mmPt{cg.frame.x + cg.frame.w/2, 60.5}
		}
		g.code = cg
	}

	objRows := int(math.Ceil(float64(len(n.Questions)) / float64(n.Columns)))
	colPitch := (PageWMM - 2*marginX) / float64(n.Columns)
	if pageNo == 1 {
		for i := range n.Questions {
			col, row := i/objRows, i%objRows
			base := marginX + float64(col)*colPitch
			cy := headerH + float64(row)*rowPitchMM + 3.5
			letters := OptionLetters(n.Questions[i].Kind, n.Questions[i].Options)
			opts := make([]mmPt, len(letters))
			lbls := make([]mmPt, len(letters))
			for j := range letters {
				opts[j] = mmPt{base + 12 + float64(j)*optPitchMM, cy}
				lbls[j] = mmPt{base + 12 + float64(j)*optPitchMM - 4.5, cy}
			}
			g.choice = append(g.choice, opts)
			g.qNumLbl = append(g.qNumLbl, mmPt{base + 3.5, cy})
			g.optLbls = append(g.optLbls, lbls)
		}
	}

	y := headerH
	if pageNo == 1 {
		y += float64(objRows)*rowPitchMM + 4
	}
	// 选做组:组标签 → 组内主观题号(1-based,按出现序);题号区印在组内第一道题上
	type eGroup struct{ members []int }
	eGroups := map[string]*eGroup{}
	var eOrder []string
	for i := range n.Subjectives {
		k := n.Subjectives[i].Elective
		if k == "" {
			continue
		}
		if eGroups[k] == nil {
			eGroups[k] = &eGroup{}
			eOrder = append(eOrder, k)
		}
		eGroups[k].members = append(eGroups[k].members, i+1)
	}
	electiveOf := map[int]*electiveGeom{} // 组内第一道主观题号 → 题号区几何
	for _, k := range eOrder {
		g := eGroups[k]
		eg := &electiveGeom{members: g.members}
		for _, q := range g.members {
			eg.labels = append(eg.labels, itoa(n.SubjectiveNumber(q-1))) // 卷面全局题号(主观题基数+序号)
		}
		// 右端对齐排涂点:每个占位 slotW mm,涂点圆心距右边距留 1mm;题号印在涂点左侧
		const slotW, circleR, edgePad = 10.0, 1.55, 1.0
		for i := range g.members {
			cx := PageWMM - marginX - edgePad - circleR - float64(len(g.members)-1-i)*slotW
			eg.points = append(eg.points, mmPt{cx, 0})
			// 前缀与题号标签的 y 在下面按第一道题的标签行补齐
		}
		electiveOf[g.members[0]] = eg // y 在下方随所在行补齐
	}
	for _, gi := range pageSubs {
		s := n.Subjectives[gi]
		g.subjectives = append(g.subjectives, subGeom{
			qNum:     mmPt{marginX + 2, y + subLabelH/2},
			boxTop:   y + subLabelH,
			boxH:     s.HeightMM,
			score:    s.Score,
			kind:     s.Kind,
			parts:    s.Parts,
			elective: electiveOf[gi+1],
		})
		if eg := electiveOf[gi+1]; eg != nil {
			rowY := y + subLabelH/2
			for i := range eg.points {
				eg.points[i].y = rowY
			}
			eg.prefix = mmPt{eg.points[0].x - electiveRMM - 3.2 - 7.0, rowY}
		}
		y += subLabelH + s.HeightMM + subGapMM
	}
	return g, nil
}

// ElectiveRow 是选做题组印在卡面上的题号区(版式 v3):学生涂所选的题号,
// 判分时同组互斥、只取所选。印在该组第一道主观题的标签行右端。
type ElectiveRow struct {
	Subjective int           // 题号区所在主观题(1-based,组内第一道)
	Members    []int         // 组内全部主观题号(1-based,升序)
	Labels     []string      // 各涂点印刷的卷面题号(如 "23"),与 Points 一一对应
	Points     []image.Point // 各涂点圆心(px)
	R          int           // 涂点半径(px)
}

// Sheet 是 Layout 的像素编译结果(300 DPI 下的权威几何),OMR 与切片器据此工作。
// 多页版式下每个 Sheet 是一页:第 1 页含客观题,主观题按容量装箱流到后续页;
// 每页都重印完整身份区(标题+页码+考号涂卡+条码/二维码),可独立扫描归属。
type Sheet struct {
	PageNo          int    // 1-based 页码
	PageCount       int    // 总页数
	pageSubs        []int  // 本页承载的全局主观题下标(0-based)
	Layout          Layout // 规范化后的 v2 版式
	Wpx, Hpx        int
	Title           image.Point    // 卷头标题文本中心(px,朝向判定用:各页共享的身份区特征)
	Locators        [4]image.Point // 定位方块中心(px),顺序 TL TR BL BR
	LocatorSidePx   int
	Choice          [][]image.Point // [题][选项] 涂卡圆心(px)
	ChoiceKinds     []string        // 每客观题题型(判读多选合法性用)
	ChoiceR         int
	Reg             [][]image.Point // [位][数字 0~9] 涂卡圆心(px);无考号区时为空(纯码制不印涂卡,由 RegHasFill 区分)
	RegR            int
	RegCode         image.Rectangle   // 考号码区(px):条码条带/二维码本体(含内部静区);纯填涂为零值
	RegCodeKind     string            // "barcode" | "qr" | ""
	PageDots        []image.Point     // 页点中心(px,多页卡):第 k 点实心 = 第 k 页;单页卡为空
	PageDotR        int               // 页点判读采样半径(px)
	VariantDots     []image.Point     // 卷种点(px,AB 卷两点:A 卷第 1 点实心,B 卷第 2 点实心);非 AB 卡为空
	SubjectiveBoxes []image.Rectangle // 每道主观题作答区(px),切片器据此裁剪
	Electives       []ElectiveRow     // 选做题号区(版式 v3);无选做题时为空
}

// Build 校验并把 mm 几何编译为第 1 页的像素几何(单页版式即整卷;多页请用 BuildBook)。
func (l Layout) Build() (*Sheet, error) {
	book, err := l.BuildBook()
	if err != nil {
		return nil, err
	}
	return book[0], nil
}

// BuildBook 把版式编译为逐页像素几何:A4 单页装不下时主观题自动流到第 2+ 页。
func (l Layout) BuildBook() ([]*Sheet, error) {
	n, err := l.normalize()
	if err != nil {
		return nil, err
	}
	if err := n.Validate(); err != nil {
		return nil, err
	}
	pages := n.paginate()
	book := make([]*Sheet, 0, len(pages))
	for k, subs := range pages {
		sh, err := n.buildSheet(k+1, len(pages), subs)
		if err != nil {
			return nil, err
		}
		book = append(book, sh)
	}
	return book, nil
}

func (l Layout) buildSheet(pageNo, pageCount int, pageSubs []int) (*Sheet, error) {
	g, err := l.geometryFor(pageNo, pageCount, pageSubs)
	if err != nil {
		return nil, err
	}
	n := l
	s := &Sheet{
		PageNo:        pageNo,
		PageCount:     pageCount,
		pageSubs:      pageSubs,
		Layout:        n,
		Wpx:           mmToPx(PageWMM),
		Hpx:           mmToPx(PageHMM),
		LocatorSidePx: mmToPx(locatorSideMM),
		ChoiceR:       mmToPx(choiceRMM),
		RegR:          mmToPx(regRMM),
		PageDotR:      mmToPx(pageDotRMM),
	}
	for _, p := range g.pageDots {
		s.PageDots = append(s.PageDots, image.Point{mmToPx(p.x), mmToPx(p.y)})
	}
	for _, p := range g.variantDots {
		s.VariantDots = append(s.VariantDots, image.Point{mmToPx(p.x), mmToPx(p.y)})
	}
	for i, p := range g.locators {
		s.Locators[i] = image.Point{mmToPx(p.x), mmToPx(p.y)}
	}
	s.Title = image.Point{mmToPx(g.title.x), mmToPx(g.title.y)}
	for qi, q := range g.choice {
		row := make([]image.Point, len(q))
		for j, p := range q {
			row[j] = image.Point{mmToPx(p.x), mmToPx(p.y)}
		}
		s.Choice = append(s.Choice, row)
		s.ChoiceKinds = append(s.ChoiceKinds, n.Questions[qi].Kind)
	}
	for _, c := range g.reg {
		col := make([]image.Point, len(c))
		for d, p := range c {
			col[d] = image.Point{mmToPx(p.x), mmToPx(p.y)}
		}
		s.Reg = append(s.Reg, col)
	}
	if g.code != nil {
		s.RegCodeKind = g.code.kind
		s.RegCode = image.Rect(
			mmToPx(g.code.body.x), mmToPx(g.code.body.y),
			mmToPx(g.code.body.x+g.code.body.w), mmToPx(g.code.body.y+g.code.body.h))
	}
	for _, sg := range g.subjectives {
		x0, y0 := mmToPx(marginX), mmToPx(sg.boxTop)
		s.SubjectiveBoxes = append(s.SubjectiveBoxes,
			image.Rect(x0, y0, mmToPx(marginX+(PageWMM-2*marginX)), y0+mmToPx(sg.boxH)))
		if sg.elective != nil {
			row := ElectiveRow{Subjective: sg.elective.members[0], Members: sg.elective.members, Labels: sg.elective.labels, R: mmToPx(electiveRMM)}
			for _, p := range sg.elective.points {
				row.Points = append(row.Points, image.Point{mmToPx(p.x), mmToPx(p.y)})
			}
			s.Electives = append(s.Electives, row)
		}
	}
	return s, nil
}

// paginate 把主观题按页容量装箱,返回每页承载的全局主观题下标(0-based)。
// 第 1 页 = 卷头 + 客观题 + 装得下的主观题;后续页 = 身份卷头 + 其余主观题。
func (l Layout) paginate() [][]int {
	n, err := l.normalize()
	if err != nil {
		return [][]int{{}} // 调用方已在 BuildBook 校验过,防御性兜底
	}
	objRows := int(math.Ceil(float64(len(n.Questions)) / float64(n.Columns)))
	capNext := PageHMM - bottomReserve - headerH
	cap := capNext - float64(objRows)*rowPitchMM - 4 // 第 1 页主观题可用高
	pages := [][]int{{}}
	for i := range n.Subjectives {
		need := subLabelH + n.Subjectives[i].HeightMM
		if pages[len(pages)-1] != nil && len(pages[len(pages)-1]) > 0 && need+subGapMM > cap {
			pages = append(pages, []int{})
			cap = capNext
		}
		pages[len(pages)-1] = append(pages[len(pages)-1], i)
		cap -= need + subGapMM
	}
	return pages
}

// PageCount 返回版式分页后的总页数(校验失败返回 0 与错误)。
func (l Layout) PageCount() (int, error) {
	if _, err := l.BuildBook(); err != nil {
		return 0, err
	}
	return len(l.paginate()), nil
}

func mmToPx(v float64) int { return int(math.Round(v * pxPerMM)) }

// boxRectMM 是渲染用的轴对齐矩形(mm 坐标)。
type boxRectMM struct{ x, y, w, h float64 }

// partScoreBoxes 计算一道拆分小问的主观题在作答区右上角的逐问得分框(mm):
// 框内印小问满分,评阅教师在框内/框旁写实际得分;切片随大题裁剪,阅卷端可见。
func partScoreBoxes(sg subGeom) []boxRectMM {
	if len(sg.parts) == 0 {
		return nil
	}
	const w, h, gap, inset = 13.0, 6.5, 2.0, 1.0
	out := make([]boxRectMM, len(sg.parts))
	for i := range out {
		out[i] = boxRectMM{
			x: PageWMM - marginX - inset - float64(len(sg.parts)-i)*w - float64(len(sg.parts)-1-i)*gap,
			y: sg.boxTop + inset,
			w: w, h: h,
		}
	}
	return out
}

// partsBreakdown 把小问分值渲染为紧凑拆解文本,如 "6+5+6"。
func partsBreakdown(parts []SubjectivePart) string {
	var b strings.Builder
	for i, p := range parts {
		if i > 0 {
			b.WriteByte('+')
		}
		b.WriteString(trimScore(p.Score))
	}
	return b.String()
}

func firstNonZero(a, b int) int {
	if a != 0 {
		return a
	}
	return b
}

// normalizeRegMode 规范化考号通道:仅空值归一为 "fill"。未知取值(如误写 "qrr")
// 原样返回,交给 Validate 报"非法通道"—— 静默改写成 fill 会让校验失效、导出的
// 卡面缺二维码通道(评审 layout.go:794)。
func normalizeRegMode(m string) string {
	if m == "" {
		return RegFill
	}
	return m
}

func firstNonZeroF(a, b float64) float64 {
	if a != 0 {
		return a
	}
	return b
}
