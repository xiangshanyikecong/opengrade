package main

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/opengrade/opengrade/auth"
	"github.com/opengrade/opengrade/card"
	"github.com/opengrade/opengrade/export"
	"github.com/opengrade/opengrade/omr"
	"github.com/opengrade/opengrade/roster"
	"github.com/opengrade/opengrade/score"
)

// handleAssign 人工确认异常卷考号:POST {"examId","student","reg"}(reg="" 撤销指派)。
func handleAssign(w http.ResponseWriter, r *http.Request, store *Store, u *auth.User) {
	var req struct {
		ExamID  string `json:"examId"`
		Student int    `json:"student"`
		Reg     string `json:"reg"`
	}
	if err := decodeJSON(r, &req); err != nil {
		httpError(w, http.StatusBadRequest, err)
		return
	}
	if ex, ok := store.Get(req.ExamID); !ok {
		httpError(w, http.StatusNotFound, fmt.Errorf("考试不存在"))
		return
	} else if !canOpenExam(u, ex, store.School) {
		httpError(w, http.StatusNotFound, fmt.Errorf("考试不存在或无权访问该考试(不在你的任教/管辖范围)"))
		return
	}
	if err := store.SetAssignment(req.ExamID, req.Student, req.Reg, u.Username); err != nil {
		httpError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleSuggest 异常卷自愈:返回某学生的考号判涂明细与名册推荐候选。
// GET /api/v1/exams/{id}/suggest/{student}
func handleSuggest(w http.ResponseWriter, r *http.Request, store *Store, u *auth.User) {
	ex, ok := store.openExamFor(r, u, true) // 异常卷推荐属阅卷流,全量
	if !ok {
		httpError(w, http.StatusNotFound, fmt.Errorf("考试不存在"))
		return
	}
	student, err := strconv.Atoi(r.PathValue("student"))
	if err != nil || student < 1 || student > len(ex.Results) {
		httpError(w, http.StatusBadRequest, fmt.Errorf("学生序号不合法"))
		return
	}
	res := ex.Results[student-1]
	if res == nil {
		// 按班分配模式下该生不在视野内(裁剪视图置 nil):给可读错误而非空指针崩溃
		httpError(w, http.StatusNotFound, fmt.Errorf("该卷不在你的阅卷视野内(按班分配),请找任务分配人"))
		return
	}
	out := map[string]any{
		"student":  student,
		"reg":      ex.AssignedReg(student),
		"regValid": res.RegValid,
		"regMarks": res.RegMarks,
		"assigned": ex.Assignments[fmt.Sprintf("s%d", student)] != "",
	}
	if ex.Roster != nil && res.RegMarks != nil {
		out["suggestions"] = roster.Suggest(res.RegMarks, ex.Roster, 3)
	}
	writeJSON(w, http.StatusOK, out)
}

// handleRosterSearch 名册手动搜索(指派兜底):GET /api/v1/exams/{id}/roster?q=李
func handleRosterSearch(w http.ResponseWriter, r *http.Request, store *Store, u *auth.User) {
	ex, ok := store.openExamFor(r, u, true)
	if !ok {
		httpError(w, http.StatusNotFound, fmt.Errorf("考试不存在"))
		return
	}
	writeJSON(w, http.StatusOK, roster.SuggestByText(ex.Roster, r.URL.Query().Get("q"), 8))
}

// handleDeleteExam 删除考试及全部数据。
// 路由层 manage 只认角色:任何组长都可到达,必须再做考试级授权 ——
// 只管三年级的组长不得凭 ID 删其他年级的考试(评审 extras.go:92 / CWE-862)。
func handleDeleteExam(w http.ResponseWriter, r *http.Request, store *Store, u *auth.User) {
	ex, ok := store.Get(r.PathValue("id"))
	if !ok || !canOpenExam(u, ex, store.School) {
		httpError(w, http.StatusNotFound, fmt.Errorf("考试不存在"))
		return
	}
	if err := store.Delete(r.PathValue("id")); err != nil {
		httpError(w, http.StatusNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// assignedResults 返回应用人工指派后的结果副本(不改动原始 OMR 数据)。
// 教师视图下被过滤的学生为 nil,原位保留以维持索引稳定。
func assignedResults(ex *Exam) []*omr.Result {
	out := make([]*omr.Result, len(ex.Results))
	for i, res := range ex.Results {
		if res == nil {
			continue
		}
		cp := *res
		if reg := ex.Assignments[fmt.Sprintf("s%d", i+1)]; reg != "" {
			cp.RegNumber = reg
			cp.RegValid = true
		}
		out[i] = &cp
	}
	return out
}

// questionLabel 生成逐题显示名(显示用卷面题号:自定义题号优先,内部位序仍取 st.Index)。
func questionLabel(ex *Exam, st score.QuestionStat) string {
	num := st.Index
	if st.Number > 0 {
		num = st.Number
	}
	if st.Index <= len(ex.Layout.Questions) {
		k := ex.Layout.Questions[st.Index-1].Kind
		return fmt.Sprintf("%d(%s)", num, kindShort(k))
	}
	if st.Elective != "" {
		return fmt.Sprintf("%d(%s·选做)", num, kindShort("subjective"))
	}
	return fmt.Sprintf("%d(%s)", num, kindShort("subjective"))
}

func kindShort(k string) string {
	switch k {
	case card.KindJudge:
		return "判断"
	case card.KindMultiple:
		return "多选"
	case card.KindFillBlank:
		return "填空"
	case card.KindSubjective:
		return "解答"
	default:
		return "单选"
	}
}

// handleExportXlsx 成绩册导出:GET /api/v1/exams/{id}/export.xlsx
// injectRosterInfo 把名册的姓名/班级(走班多班用 | 连接)注入成绩行,导出成绩册用。
func injectRosterInfo(ex *Exam, rep *score.Report) {
	byReg := map[string]roster.Student{}
	for _, st := range ex.Roster {
		byReg[st.Reg] = st
	}
	for i := range rep.Students {
		l := &rep.Students[i]
		if st, ok := byReg[l.RegNumber]; ok {
			l.Name = st.Name
			l.ClassInfo = strings.Join(st.AllClasses(), "|")
		}
	}
}

// exportReport 统一成绩册(xlsx/CSV)导出口径:
//   - 行按教师可见班级裁剪,但「排名」一律取全卷真实口径 —— 单班教师导出的
//     「第 N 名」也是全卷名次,与成绩条/组长导出对得上(此前成绩册是班内名次,两份材料打架);
//   - 匿名阅卷下,非建卷人/组长/管理员的导出抹去考号与姓名(阅卷面板的导出链接不再击穿匿名)。
func (s *Store) exportReport(r *http.Request, u *auth.User) (*Exam, *score.Report, []string, bool) {
	ex, full, ok := s.openExamForSnap(r, u, false) // 行按任教班级过滤;排名用同快照全卷
	if !ok {
		return nil, nil, nil, false
	}
	repFull := score.Merge(full.Layout.Questions, full.ObjectiveKey, assignedResults(full), full.Layout.Subjectives, full.Grades, full.Layout.Scoring)
	rankByReg := map[string]int{}
	for _, l := range repFull.Students {
		rankByReg[l.RegNumber] = l.Rank
	}
	rep := score.Merge(ex.Layout.Questions, ex.ObjectiveKey, assignedResults(ex), ex.Layout.Subjectives, ex.Grades, ex.Layout.Scoring)
	for i := range rep.Students {
		if rk, ok := rankByReg[rep.Students[i].RegNumber]; ok {
			rep.Students[i].Rank = rk
		}
	}
	privileged := u.Role == auth.RoleAdmin || u.Role == auth.RoleLeader || full.CreatedBy == u.Username
	if full.Anonymous && !privileged {
		for i := range rep.Students {
			rep.Students[i].RegNumber = ""
			rep.Students[i].Name = ""
			rep.Students[i].ClassInfo = ""
		}
	} else {
		injectRosterInfo(full, rep)
	}
	labels := make([]string, len(rep.PerQuestion))
	for i, q := range rep.PerQuestion {
		labels[i] = questionLabel(full, q)
	}
	return full, rep, labels, true
}

func handleExportXlsx(w http.ResponseWriter, r *http.Request, store *Store, u *auth.User) {
	ex, rep, labels, ok := store.exportReport(r, u)
	if !ok {
		httpError(w, http.StatusNotFound, fmt.Errorf("考试不存在"))
		return
	}
	data, err := export.ScoresXlsxZip(rep, labels, knowledgeStatsOf(ex))
	if err != nil {
		httpError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=opengrade-%s.xlsx", ex.ID))
	_, _ = w.Write(data)
}

// handleExplainXlsx 单卷逐题得分解释表(吸收自 OMRChecker should_explain_scoring):
// GET /api/v1/exams/{id}/explain.xlsx —— 每行一名学生一道客观题的
// 作答/参考答案/判定/得分,判分争议(尤其带漏选部分分/倒扣方案时)一查便知。
// 访问范围与匿名保护与成绩册导出同口径(exportReport)。
func handleExplainXlsx(w http.ResponseWriter, r *http.Request, store *Store, u *auth.User) {
	ex, rep, labels, ok := store.exportReport(r, u)
	if !ok {
		httpError(w, http.StatusNotFound, fmt.Errorf("考试不存在"))
		return
	}
	ar := assignedResults(ex)
	labelByIndex := map[int]string{}
	for i, q := range rep.PerQuestion {
		if i < len(labels) {
			labelByIndex[q.Index] = labels[i]
		}
	}
	rows := [][]any{{"卷号", "考号", "姓名", "班级", "题号", "题目", "满分", "我的作答", "参考答案", "判定", "得分"}}
	for _, l := range rep.Students {
		if l.Absent {
			continue
		}
		var res *omr.Result
		if l.Index >= 1 && l.Index-1 < len(ar) {
			res = ar[l.Index-1]
		}
		for qi := 0; qi < len(ex.ObjectiveKey) && qi < len(ex.Layout.Questions); qi++ {
			key := ex.ObjectiveKey[qi]
			if key == "" {
				continue // 空键题不判分,无解释意义
			}
			ans := ""
			if res != nil && qi < len(res.Answers) {
				ans = res.Answers[qi]
			}
			spec := ex.Layout.Questions[qi]
			rule := ex.Layout.Scoring.RuleFor(qi + 1)
			earned, verdict := score.Evaluate(spec, rule, ans, key)
			qNum := ex.Layout.QuestionNumber(qi) // 卷面题号(自定义题号优先)
			label := labelByIndex[qi+1]
			if label == "" {
				label = fmt.Sprintf("%d(客观)", qNum)
			}
			rows = append(rows, []any{l.Index, l.RegNumber, l.Name, l.ClassInfo, qNum, label,
				score.FullScore(spec, rule), ans, key, score.VerdictLabel(verdict), earned})
		}
	}
	data, err := export.ExplainXlsxZip(rows)
	if err != nil {
		httpError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=explain-%s.xlsx", ex.ID))
	_, _ = w.Write(data)
}

// handleExportCSV 成绩册 CSV 导出(与 xlsx 同口径:可见行 + 全卷排名 + 匿名保护)。
func handleExportCSV(w http.ResponseWriter, r *http.Request, store *Store, u *auth.User) {
	ex, rep, _, ok := store.exportReport(r, u)
	if !ok {
		httpError(w, http.StatusNotFound, fmt.Errorf("考试不存在"))
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=opengrade-%s.csv", ex.ID))
	_, _ = w.Write(export.ScoresCSV(rep))
}

// handleExportFullZip 开放数据协议 v1:一键打包全部原始数据(版式/答案/OMR 结果/
// 评分日志/报告/名册/切片原图),学校数据随时可整包带走、迁移、审计。
func handleExportFullZip(w http.ResponseWriter, r *http.Request, store *Store, u *auth.User) {
	ex, _, ok := store.openExamForSnap(r, u, false) // 导出按任教班级过滤(ex 为裁剪视图)
	if !ok {
		httpError(w, http.StatusNotFound, fmt.Errorf("考试不存在"))
		return
	}
	privileged := u.Role == auth.RoleAdmin || u.Role == auth.RoleLeader || ex.CreatedBy == u.Username
	anon := ex.Anonymous && !privileged
	// 是否全卷视图:决定 README 的"部分导出"标注口径(评审 extras.go:320/321)
	fullView := u.Role == auth.RoleAdmin
	if u.Role == auth.RoleLeader {
		fullView = len(u.Grades) == 0 || store.School == nil || len(store.School.Snapshot()) == 0
	} else if u.Role == auth.RoleTeacher {
		classes := append(append([]string(nil), u.AllClasses()...), u.HeadClasses...)
		fullView = len(classes) == 0 // 未配置任教班级 = 仅本人创建的考试 = 全量
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=opengrade-%s-full.zip", ex.ID))
	zw := zip.NewWriter(w)
	// zip 的中央目录在 Close 时才写出:失败意味着客户端拿到截断的包,
	// 此时响应头已发无法改状态码,至少要把事故留在日志里。
	defer func() {
		if err := zw.Close(); err != nil {
			log.Printf("全量数据包 zip 收尾失败 exam=%s: %v", ex.ID, err)
		}
	}()

	if !anon {
		// exam.json 直接序列化本次加载的考试快照:与下方 report.json 出自同一评分状态 ——
		// 此前读盘文件可能仍在评分去抖窗口内,包内原始数据与报告口径错位(评审 extras.go:326);
		// 教师视图下即"从授权视图生成裁剪后的原始数据",不再泄出全场名册与评分(评审 extras.go:320)。
		if b, err := json.MarshalIndent(ex, "", "  "); err == nil {
			if fh, err2 := zw.Create("opengrade/exam.json"); err2 == nil {
				_, _ = fh.Write(b)
			}
		} else {
			log.Printf("全量数据包 exam.json 序列化失败 exam=%s: %v", ex.ID, err)
		}
	}
	// 版式与答案独立成文件,便于第三方工具直接消费
	layoutJSON, _ := json.MarshalIndent(ex.Layout, "", "  ")
	keyJSON, _ := json.MarshalIndent(map[string]any{"version": 1, "answers": ex.ObjectiveKey}, "", "  ")
	report := score.Merge(ex.Layout.Questions, ex.ObjectiveKey, assignedResults(ex), ex.Layout.Subjectives, ex.Grades, ex.Layout.Scoring)
	if !anon {
		injectRosterInfo(ex, report)
	} else {
		for i := range report.Students {
			report.Students[i].RegNumber = ""
		}
	}
	reportJSON, _ := json.MarshalIndent(report, "", "  ")
	for name, content := range map[string][]byte{
		"opengrade/layout.json": layoutJSON,
		"opengrade/key.json":    keyJSON,
		"opengrade/report.json": reportJSON,
	} {
		if fh, err := zw.Create(name); err == nil {
			_, _ = fh.Write(content)
		}
	}
	// 切片原图:只包含裁剪视图下的有效卷位 —— 单班教师导出不得带走他班学生
	// 的主观题作答(评审 extras.go:348)。切片文件名 s%02d_*,卷号 = Results 下标+1。
	allow := map[string]bool{}
	for i := range ex.Results {
		if ex.Results[i] != nil {
			allow[fmt.Sprintf("%02d", i+1)] = true
		}
	}
	sliceDir := store.SliceDir(ex.ID)
	entries, _ := os.ReadDir(sliceDir)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, n := range names {
		if !fullView && !sliceOwnedBy(n, allow) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(sliceDir, n))
		if err != nil {
			continue
		}
		if fh, err := zw.Create("opengrade/slices/" + n); err == nil {
			_, _ = fh.Write(b)
		}
	}
	// 说明文件(开放数据协议 v1)
	readme := `OpenGrade 开放数据包(协议 v1)
================================
layout.json   答题卡版式(几何契约,公开格式)
key.json      客观题参考答案
report.json   合并统分报告(成绩单 + 逐题得分率)
exam.json     会话原始数据:OMR 识别结果(含逐位考号明细)、人工评分日志(含笔迹)、名册与指派记录
slices/       主观题作答切片原图(PNG,300 DPI 矫正后)

本数据包由学校本机系统导出,归学校所有;任何工具均可按上述结构读取,无厂商锁定。
`
	if !fullView {
		// 按权限裁剪过的包明确标注为部分导出:README 不再承诺"全部原始数据"(评审 extras.go:321)
		readme += "\n注:本次导出按导出者的数据范围裁剪(部分导出),exam.json 与 slices/ 仅含其可见卷位。\n"
	}
	if fh, err := zw.Create("opengrade/README.txt"); err == nil {
		_, _ = fh.Write([]byte(readme))
	}
}

// sliceOwnedBy 判定切片文件是否属于允许列表中的卷号(文件名 s%02d_*.png/jpg)。
func sliceOwnedBy(name string, allow map[string]bool) bool {
	if len(name) < 4 || name[0] != 's' {
		return false
	}
	i := 1
	for i < len(name) && name[i] >= '0' && name[i] <= '9' {
		i++
	}
	if i <= 1 || i >= len(name) || name[i] != '_' {
		return false
	}
	return allow[name[1:i]]
}

// handleReviewPPTX 讲评课件一键生成(开源基础版):
// 自动聚合得分率低于阈值的题目 —— 客观题给正确答案与选项人数分布,
// 主观题抓取"典型满分"与"待改进"作答切片(切片不含姓名,天然脱敏)。
// GET /api/v1/exams/{id}/review.pptx?low=0.6
func handleReviewPPTX(w http.ResponseWriter, r *http.Request, store *Store, u *auth.User) {
	ex, ok := store.openExamFor(r, u, false) // 导出按任教班级过滤
	if !ok {
		httpError(w, http.StatusNotFound, fmt.Errorf("考试不存在"))
		return
	}
	low, err := strconv.ParseFloat(r.URL.Query().Get("low"), 64)
	// NaN 与比较恒假会绕过区间检查,概览显示 NaN%:正区间判断,非法值回退默认(评审 extras.go:390)
	if err != nil || !(low > 0 && low < 1) {
		low = 0.6
	}
	rep := score.Merge(ex.Layout.Questions, ex.ObjectiveKey, assignedResults(ex), ex.Layout.Subjectives, ex.Grades, ex.Layout.Scoring)

	overview := []string{
		fmt.Sprintf("卷数 %d · 卷面满分 %.0f · 均分 %.1f(%.0f%%)", rep.Count, rep.Total, rep.Mean, 100*rep.Mean/max(1, rep.Total)),
		fmt.Sprintf("得分率低于 %.0f%% 的题目 %d 道(本课件逐题讲评)", 100*low, len(score.LowRateQuestions(rep, low))),
	}
	var slides []export.ReviewSlide
	for _, q := range score.LowRateQuestions(rep, low) {
		if len(slides) >= 12 {
			slides = append(slides, export.ReviewSlide{Title: "更多低分率题目", Lines: []string{"其余题目见成绩册细目表,本轮课件截取前 12 题"}})
			break
		}
		qNum := q.Index
		if q.Number > 0 {
			qNum = q.Number
		}
		rs := export.ReviewSlide{
			Title: fmt.Sprintf("第 %d 题(%s)得分率 %.0f%%", qNum, questionLabel(ex, q), q.Rate*100),
		}
		if q.Index <= len(ex.Layout.Questions) { // 客观题:正确答案 + 选项分布
			qi := q.Index - 1
			spec := ex.Layout.Questions[qi]
			letters := card.OptionLetters(spec.Kind, spec.Options)
			dist := map[string]int{}
			for _, res := range ex.Results {
				// 与逐题统计同口径:作废/卷种待指派卷的作答不进选项分布
				if res == nil || res.Absent || res.Voided || res.PendingVariant || qi >= len(res.Answers) {
					continue
				}
				if ans := res.Answers[qi]; ans != "" {
					dist[ans]++
				}
			}
			rs.Lines = append(rs.Lines,
				fmt.Sprintf("满分 %s · 正确答案:%s", trimMax(spec.Score), ex.ObjectiveKey[qi]),
				fmt.Sprintf("作答 %d 人,答对 %d 人", q.Attempted, q.Correct))
			for _, l := range letters {
				note := ""
				if l == ex.ObjectiveKey[qi] {
					note = " ← 正确"
				}
				rs.Lines = append(rs.Lines, fmt.Sprintf("选 %s:%d 人%s", l, dist[l], note))
			}
		} else { // 主观题:典型满分 + 待改进切片
			sq := q.Index - len(ex.Layout.Questions)
			privileged := u.Role == auth.RoleAdmin || u.Role == auth.RoleLeader || ex.CreatedBy == u.Username
			best, worst := pickTypicalSlices(ex, sq, ex.Anonymous && !privileged)
			for _, p := range []struct {
				student int
				label   string
			}{best, worst} {
				if p.student == 0 {
					continue
				}
				b, err := os.ReadFile(filepath.Join(store.SliceDir(ex.ID),
					fmt.Sprintf("s%02d_q%02d.png", p.student, sq)))
				if err != nil {
					continue
				}
				rs.Images = append(rs.Images, export.ReviewImage{Data: b, Label: p.label})
			}
			rs.Lines = append(rs.Lines, fmt.Sprintf("满分 %s · 已阅 %d/%d · 均分 %s",
				trimMax(q.Max), q.Graded, q.Count, trimFloat(q.Mean)))
		}
		slides = append(slides, rs)
	}
	if len(slides) == 0 {
		slides = append(slides, export.ReviewSlide{Title: "本卷无低分率题目", Lines: []string{"全部题目得分率达到讲评线以上"}})
	}
	data, err := export.ReviewPPTXZip(fmt.Sprintf("试卷讲评 · 考试 %s", ex.ID), overview, slides)
	if err != nil {
		httpError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.presentationml.presentation")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=opengrade-%s-review.pptx", ex.ID))
	_, _ = w.Write(data)
}

// pickTypicalSlices 选出某主观题的最高分与最低分已阅学生(讲评典型样本)。
// 拆分小问的题按小问之和计(全部小问已阅才进入样本)。
// anon=true(匿名阅卷且请求者非特权)时图注不带考号 —— xlsx/csv 已做的匿名口径
// 不能被讲评课件这条出口击穿(切片图像本身就是笔迹,考号是唯一可抹的标识)。
func pickTypicalSlices(ex *Exam, question int, anon bool) (best, worst struct {
	student int
	label   string
}) {
	type sg struct {
		student int
		s       float64
	}
	var graded []sg
	for si := range ex.Results {
		res := ex.Results[si]
		// 典型样本与统计口径一致:作废/缺考/卷种待指派卷不入选(作废卷曾计入"典型满分")
		if res == nil || res.Absent || res.Voided || res.PendingVariant {
			continue
		}
		if s, done, _ := score.SubjectiveScore(ex.Layout.Subjectives[question-1], ex.Grades, si+1, question); done {
			graded = append(graded, sg{si + 1, s})
		}
	}
	if len(graded) == 0 {
		return
	}
	sort.Slice(graded, func(i, j int) bool { return graded[i].s > graded[j].s })
	best.student = graded[0].student
	// 只有实际达到满分才叫"典型满分",否则是"最高分样本"(满分 10、最高已阅 5 的
	// 卷子不该顶着满分标签进讲评课件,评审 extras.go:496)
	bestLabel := "最高分样本"
	if graded[0].s >= score.SubjectiveMax(ex.Layout.Subjectives[question-1])-0.001 {
		bestLabel = "典型满分"
	}
	best.label = typicalLabel(ex, graded[0].student, graded[0].s, anon, bestLabel)
	worst.student = graded[len(graded)-1].student
	worst.label = typicalLabel(ex, graded[len(graded)-1].student, graded[len(graded)-1].s, anon, "待改进")
	return
}

func typicalLabel(ex *Exam, student int, s float64, anon bool, kind string) string {
	if anon {
		return fmt.Sprintf("%s:第 %d 卷(%.1f 分)", kind, student, s)
	}
	return fmt.Sprintf("%s:考号 %s(%.1f 分)", kind, ex.AssignedReg(student), s)
}

func trimMax(f float64) string {
	s := fmt.Sprintf("%.1f", f)
	s = strings.TrimRight(s, "0")
	return strings.TrimSuffix(s, ".")
}

func trimFloat(f float64) string {
	s := fmt.Sprintf("%.2f", f)
	s = strings.TrimRight(s, "0")
	return strings.TrimSuffix(s, ".")
}
