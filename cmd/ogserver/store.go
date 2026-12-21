package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opengrade/opengrade/card"
	"github.com/opengrade/opengrade/omr"
	"github.com/opengrade/opengrade/roster"
	"github.com/opengrade/opengrade/score"
)

// Exam 是一场考试的服务端会话:版式、参考答案、各卷 OMR 结果、
// 主观题切片索引与人工评分。全部数据落在本机 data/ 目录,可整目录打包迁移。
type Exam struct {
	ID           string                 `json:"id"`
	CreatedAt    time.Time              `json:"createdAt"`
	Layout       card.Layout            `json:"layout"`               // 规范化 v2 版式
	ObjectiveKey []string               `json:"objectiveKey"`         // 客观题参考答案
	Results      []*omr.Result          `json:"results"`              // 按上传顺序排列;下标+1 = 学生号
	Grades       map[string]score.Grade `json:"grades"`               // key: score.GradeKey(s, q)
	Threshold    string                 `json:"threshold"`            // 读卡二值化方式
	Preprocess   *omr.Preprocess        `json:"preprocess,omitempty"` // 判读前灰度预处理链(中值/伽马/CLAHE)
	// Imposition 拼版(一卡多人):0=普通单卡;2 = 一张 A3 横放印左右两份 A4 卡,
	// 上传的扫描件先按角标聚类切分回单卡再判读(omr.SplitImpose)。多页版式不支持(建考 400)。
	Imposition  int               `json:"imposition,omitempty"`
	Roster      []roster.Student  `json:"roster,omitempty"`
	Assignments map[string]string `json:"assignments,omitempty"` // "s{学生号}" → 人工确认的考号
	CreatedBy   string            `json:"createdBy,omitempty"`   // 建考账号
	Name        string            `json:"name,omitempty"`        // 考试名称(教师起名,展示用;空则界面用编号/学科等兜底)
	Subject     string            `json:"subject,omitempty"`     // 学科(教师按学科过滤考试)
	Tasks       map[string]string `json:"tasks,omitempty"`       // 阅卷任务分配:"q{主观题号}" → 阅卷教师账号
	TaskMode    string            `json:"taskMode,omitempty"`    // 分配模式:"" | "question" | "class"
	ClassTasks  map[string]string `json:"classTasks,omitempty"`  // 按班分配:"{班级}" → 教师账号(班主任改本班)
	Published   bool              `json:"published,omitempty"`   // 成绩发布开关(教师确认后学生/家长可查)
	PublishedAt *time.Time        `json:"publishedAt,omitempty"` // 发布时间

	// 考试元数据(教务口径:考试日期/学期/类型/同场分组)。
	// ExamDate 为 "2006-01-02";趋势轴、列表排序、年级总表都以它优先(CreatedAt 兜底)。
	ExamDate  string `json:"examDate,omitempty"`
	Term      string `json:"term,omitempty"`      // 学期,如 2025-2026上
	ExamType  string `json:"examType,omitempty"`  // 类型:月考/期中/期末/单元/周测/其他
	ExamGroup string `json:"examGroup,omitempty"` // 同场分组:同一次考试的多科共用一个标签(如 "2025期中"),聚合出年级总分工表
	Session   string `json:"session,omitempty"`   // 场次(全校场次表 school.json.sessions 之一,如 第1节):同日同场次跨考试的监考冲突检测依据

	Anonymous bool              `json:"anonymous,omitempty"` // 匿名阅卷:阅卷工作台不显示考号
	TaskDue   map[string]string `json:"taskDue,omitempty"`   // 任务截止时间:"q{题号}" 或 "{班级}" → "2006-01-02"

	ManualFull float64  `json:"manualFull,omitempty"` // >0 = 手工成绩考试(免版式建考):单科直录分数,满分即此值
	Appeals    []Appeal `json:"appeals,omitempty"`    // 学生/家长成绩复核申请(发布后)
	// AppealBlocked 本场复核申请拉黑:考号 → 原因(可空)。被拉黑考号不能再对本场发起申请,
	// 只作用于这一场考试;屡教不改的恶意申请走全校黑名单(school.json 的 appealBans)。
	AppealBlocked map[string]string `json:"appealBlocked,omitempty"`
	Rooms         *RoomPlan         `json:"rooms,omitempty"` // 考场编排方案(生成后落盘,可微调)
	Audit         []AuditEntry      `json:"audit,omitempty"` // 关键操作留痕(改答案/改分/发布/指派)

	// AB 卷(版式 v3):A 卷即 Layout;B 卷客观题序可打乱,主观题区两版强制一致(建考校验)。
	// 作答入库时按 OrderB 归一为规范题号,统分/导出/趋势与单卷考试完全同口径。
	ShortID       string            `json:"shortId,omitempty"`       // 考试短号(4 位数字):复合码(短号+卷种位+考号)前缀,扫描时核对归属
	LayoutB       *card.Layout      `json:"layoutB,omitempty"`       // B 卷版式(Variant=B);无则非 AB 考试
	KeyB          []string          `json:"keyB,omitempty"`          // B 卷客观题参考答案(已归一为规范题号序)
	OrderB        []int             `json:"orderB,omitempty"`        // B 卷题序对照:卡面第 i 题对应规范题号 OrderB[i-1]
	AssignVariant map[string]string `json:"assignVariant,omitempty"` // 人工指派卷种:"s{卷号}" → "A"/"B"(卷种判不出时裁决)

	// 发布后语义:Dirty = 发布之后又发生过改分/补传/改答案等数据变更。
	// 学生端看到的是实时重算,发布方需要「重新发布」收口(清 Dirty、刷新发布时间)。
	Dirty bool `json:"dirty,omitempty"`
	// Acked 是残卷告警(缺页/页序不可信)的人工接受标记:"s{卷号}" → true。
	// 已接受的卷不再计入「异常待处理」阶段(重扫整份或作废可真正解决)。
	Acked map[string]bool `json:"acked,omitempty"`
}

// Appeal 是一条成绩复核申请:学生/家长在成绩发布后发起,教师裁决(回复/改分)。
type Appeal struct {
	Time       time.Time  `json:"time"`
	By         string     `json:"by"` // 发起人考号
	Reason     string     `json:"reason"`
	Status     string     `json:"status"`          // open | resolved
	Reply      string     `json:"reply,omitempty"` // 教师回复
	ResolvedBy string     `json:"resolvedBy,omitempty"`
	ResolvedAt *time.Time `json:"resolvedAt,omitempty"`
}

// RoomPlan 是考场编排方案:按名册生成、落盘持久化,支持座位对调与监考指派。
type RoomPlan struct {
	Size  int    `json:"size"`  // 每场目标人数(生成参数,留档)
	Group string `json:"group"` // 编排方式:class=同班聚齐(按主班)|reg=纯考号序
	Rooms []Room `json:"rooms"`
}

// Room 是一个考场:名称、监考与座位表。
type Room struct {
	Name    string `json:"name"`              // 考场名(R01、R02…)
	Proctor string `json:"proctor,omitempty"` // 监考教师账号
	Seats   []Seat `json:"seats"`
}

// Seat 是一个座位;Reg 为空表示空座(可通过对调把学生移过来)。
type Seat struct {
	Idx   int    `json:"idx"` // 座位号(场内 1-based)
	Reg   string `json:"reg,omitempty"`
	Name  string `json:"name,omitempty"`
	Class string `json:"class,omitempty"` // 主班(打印座位表用)
}

// AuditEntry 是一条操作审计记录:谁、何时、对考试做了什么,用于合规追溯。
type AuditEntry struct {
	Time   time.Time `json:"time"`
	By     string    `json:"by"`
	Action string    `json:"action"`           // setKey | setGrade | assign | publish | unpublish
	Detail string    `json:"detail,omitempty"` // 人类可读的变更说明
}

// NewExam 是 Create 的入参包。
type NewExam struct {
	Layout     card.Layout
	Key        []string
	Results    []*omr.Result
	Slices     [][]omr.Slice
	Pages      []*image.Gray   // 矫正后的整卷图(答卷回溯;单页版式每生一张)
	PageGroups [][]*image.Gray // 多页版式:每生按页序的矫正图组(第 1 页兼容旧文件名)
	Threshold  string
	Preprocess *omr.Preprocess
	Imposition int // 拼版:0/2(A3 横放 2 拼,上传件先切分再判读)
	CreatedBy  string
	Name       string
	Subject    string
	Roster     []roster.Student

	ExamDate   string  // 考试日期 YYYY-MM-DD
	Term       string  // 学期
	ExamType   string  // 类型
	ExamGroup  string  // 同场分组
	Session    string  // 场次(全校场次表之一)
	ManualFull float64 // 手工成绩考试满分(>0 = 手工成绩考试)

	ShortID string // 考试短号(AB 卷复合码)

	Overlays [][][]byte   // 逐生逐页判读叠加图(PNG 编码,与 PageGroups 平行;nil=未生成)
	LayoutB  *card.Layout // B 卷版式
	KeyB     []string     // B 卷答案(规范序)
	OrderB   []int        // B 卷题序对照
}

// AssignedReg 返回某学生的最终考号:人工指派优先,否则用 OMR 判读值。
func (ex *Exam) AssignedReg(student int) string {
	if ex.Assignments != nil {
		if reg, ok := ex.Assignments[fmt.Sprintf("s%d", student)]; ok {
			return reg
		}
	}
	if student >= 1 && student <= len(ex.Results) {
		if res := ex.Results[student-1]; res != nil {
			return res.RegNumber
		}
	}
	return ""
}

// Store 是考试会话的文件存储(目录 + JSON,零外部依赖)。
// 内存模型 = 全量轻量摘要 + 按需加载的全量考试缓存:
//   - summaries 启动时全量载入(data/<id>/summary.json,每场约 1~10KB),支撑
//     考试列表/我的任务/学生端列表/年级总表的粗筛与展示 —— 内存不随考试总数线性增长,
//     上千场考试也可正常启动与列表;
//   - exams 是全量考试的 LRU 缓存(驻留上限 cacheMax),首次访问按需从 exam.json 加载;
//     脏考试(待落盘)钉住不逐,仅逐干净缓存(盘上状态与内存一致,逐出零损失);
//   - 写路径分两档:关键操作(建考/删除/补传/发布/改答案等)同步原子落盘;
//     评分类热路径(SetGrade/SetGradePart 等)只改内存并标记脏,由后台 flusher
//     去抖合并落盘(缺省 1s)。崩溃丢失窗口 = 一个去抖周期内的评分类改动(可重录)。
//
// SQLite 迁移经 2026-10 依赖评审否决:纯 Go 驱动引入数十个间接依赖违反零依赖红线,
// mattn 需 cgo(Windows 构建不可行),而瓶颈已由去抖落盘 + 摘要索引消解(roadmap M-Store)。
type Store struct {
	mu       sync.Mutex
	dir      string
	exams    map[string]*Exam // 全量考试 LRU 缓存(非全量集合;全量以 summaries 为准)
	shortSeq int              // 考试短号发号器(1000 起,重启后按存量去重续发)
	School   *School          // 组织架构(年级↔班级),newServer 装配;nil=未配置(权限判定按全看兜底)

	summaries map[string]*ExamSummary // 全量轻量索引(启动全量载入)
	dirty     map[string]*Exam        // 待落盘考试(去抖合并;nil = flusher 未启动,markDirty 退回同步)
	rev       map[string]uint64       // 每考试变更版本号:flusher 校验克隆是否已被更新的同步写取代
	access    map[string]uint64       // LRU 访问代(仅缓存中的考试)
	accessSeq uint64
	cacheMax  int

	flushEvery time.Duration
	stopFlush  chan struct{}
	stopDone   chan struct{}

	// 阅卷分片租约:examID → "s{学生号}_q{题号}" → 租约。纯内存会话态(见 lease.go):
	// 不落盘、不进快照/摘要,服务重启或考试驱逐即清空,由 TTL 与重新领取自愈。
	leases map[string]map[string]sliceLease
}

// defaultFlushEvery 评分类变更的去抖落盘周期;defaultCacheMax 全量考试驻留上限。
const (
	defaultFlushEvery = time.Second
	defaultCacheMax   = 64
)

// ExamSummary 是一场考试的轻量索引(data/<id>/summary.json,开放数据格式的一部分):
// 列表/我的任务/学生端列表/年级总表只看它即可工作,全量考试数据按需加载。
// 每次考试状态变更(同步 save 或去抖 flush)随 exam.json 一并原子重写。
type ExamSummary struct {
	ID         string    `json:"id"`
	CreatedAt  time.Time `json:"createdAt"`
	CreatedBy  string    `json:"createdBy,omitempty"`
	Name       string    `json:"name,omitempty"`
	Subject    string    `json:"subject,omitempty"`
	ExamDate   string    `json:"examDate,omitempty"`
	Term       string    `json:"term,omitempty"`
	ExamType   string    `json:"examType,omitempty"`
	ExamGroup  string    `json:"examGroup,omitempty"`
	Session    string    `json:"session,omitempty"`
	ManualFull float64   `json:"manualFull,omitempty"`
	Published  bool      `json:"published,omitempty"`
	ShortID    string    `json:"shortId,omitempty"`

	Students       int `json:"students"`                 // 已扫卷数(含缺考占位)
	Objective      int `json:"objective"`                // 客观题数
	Subjective     int `json:"subjective"`               // 主观题数
	PendingAppeals int `json:"pendingAppeals,omitempty"` // 待处理复核申请数(列表角标)

	Classes  []string `json:"classes,omitempty"`  // 名册班级并集(可见性判定)
	Proctors []string `json:"proctors,omitempty"` // 考场监考并集(跨考试监考冲突粗筛)
	// Regs 是未作废卷的最终考号(人工指派优先,findIndex 同口径),**升序存储**:
	// 学生端粗筛(哪些考试有我)按二分查找,千场考试 × 千人名册时把锁内比对从
	// O(考试×名册) 降到 O(考试×log 名册) —— 发布瞬间查分高峰的主路径。
	Regs []string `json:"regs,omitempty"`

	Tasks      map[string]string `json:"tasks,omitempty"`      // 按题任务:"q{n}" → 教师
	ClassTasks map[string]string `json:"classTasks,omitempty"` // 按班任务:班级 → 教师
	TaskDue    map[string]string `json:"taskDue,omitempty"`    // 截止时间
	TaskMode   string            `json:"taskMode,omitempty"`

	Stage stageView `json:"stage"` // 阶段机看板数字(examStage 派生结果的持久化)
}

// identity 返回可见性判定所需的最小视图(与全量考试同口径,见 scope.go)。
func (sm *ExamSummary) identity() examIdentity {
	return examIdentity{CreatedBy: sm.CreatedBy, Subject: sm.Subject, Classes: sm.Classes}
}

// computeSummary 从全量考试派生轻量摘要(纯函数;调用方持锁或持有快照)。
func computeSummary(ex *Exam) *ExamSummary {
	sm := &ExamSummary{
		ID: ex.ID, CreatedAt: ex.CreatedAt, CreatedBy: ex.CreatedBy,
		Name: ex.Name, Subject: ex.Subject, ExamDate: ex.ExamDate, Term: ex.Term, ExamType: ex.ExamType,
		ExamGroup: ex.ExamGroup, Session: ex.Session, ManualFull: ex.ManualFull,
		Published: ex.Published, ShortID: ex.ShortID,
		Students:   len(ex.Results),
		Objective:  len(ex.Layout.Questions),
		Subjective: len(ex.Layout.Subjectives),
		Classes:    examClasses(ex),
		Proctors:   examProctors(ex),
		Tasks:      ex.Tasks, ClassTasks: ex.ClassTasks, TaskDue: ex.TaskDue, TaskMode: ex.TaskMode,
		Stage: examStage(ex),
	}
	for _, a := range ex.Appeals {
		if a.Status == "open" {
			sm.PendingAppeals++
		}
	}
	for i := range ex.Results {
		res := ex.Results[i]
		if res == nil || res.Voided {
			continue
		}
		if reg := ex.AssignedReg(i + 1); reg != "" {
			sm.Regs = append(sm.Regs, reg)
		}
	}
	sort.Strings(sm.Regs) // 学生端二分粗筛的主路径,见 Regs 注释
	return sm
}

// summaryHasReg 二分判定考号是否在摘要考号集内(Regs 升序,computeSummary 保证)。
func summaryHasReg(sm *ExamSummary, reg string) bool {
	i := sort.SearchStrings(sm.Regs, reg)
	return i < len(sm.Regs) && sm.Regs[i] == reg
}

// writeSummaryFile 原子落盘摘要(与 exam.json 同目录)。
func writeSummaryFile(dir string, sm *ExamSummary) error {
	b, err := json.MarshalIndent(sm, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, "summary.json"), b, 0o644)
}

// bumpRevLocked 递增考试变更版本号(flusher 旧克隆检测;调用方持锁)。
func (s *Store) bumpRevLocked(id string) {
	if s.rev == nil {
		return
	}
	s.rev[id]++
}

func NewStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	s := &Store{dir: dir, exams: map[string]*Exam{}, summaries: map[string]*ExamSummary{},
		dirty: map[string]*Exam{}, rev: map[string]uint64{}, access: map[string]uint64{},
		leases:     map[string]map[string]sliceLease{},
		cacheMax:   defaultCacheMax,
		flushEvery: defaultFlushEvery, stopFlush: make(chan struct{}), stopDone: make(chan struct{})}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		id := e.Name()
		examPath := filepath.Join(dir, id, "exam.json")
		sumPath := filepath.Join(dir, id, "summary.json")
		examSt, err := os.Stat(examPath)
		if err != nil {
			continue // 无 exam.json(半建目录/外来文件)不阻塞启动
		}
		// 摘要存在且不旧于 exam.json → 只读摘要(轻量启动的主路径)。
		// 摘要缺失或更旧(写 exam 后写 summary 前断电)→ 全量载入重建一次,不驻留内存。
		sumSt, sumErr := os.Stat(sumPath)
		if sumErr == nil && !examSt.ModTime().After(sumSt.ModTime()) {
			b, err := os.ReadFile(sumPath)
			if err == nil {
				var sm ExamSummary
				if json.Unmarshal(b, &sm) == nil && sm.ID != "" {
					sort.Strings(sm.Regs) // 旧版摘要 Regs 是卷序:载入归一化,保二分口径
					s.summaries[sm.ID] = &sm
					continue
				}
			}
		}
		b, err := os.ReadFile(examPath)
		if err != nil {
			continue
		}
		var ex Exam
		if err := json.Unmarshal(b, &ex); err != nil {
			continue // 损坏的会话不阻塞启动
		}
		if ex.ID == "" {
			ex.ID = id
		}
		migrateExam(&ex)
		sm := computeSummary(&ex)
		if err := writeSummaryFile(filepath.Join(dir, id), sm); err != nil {
			log.Printf("重建考试 %s 摘要失败: %v", id, err)
		}
		s.summaries[ex.ID] = sm
		// 全量考试不进缓存:启动内存 O(考试总数×摘要),首次访问再懒加载
	}
	go s.flushLoop()
	return s, nil
}

// markDirtyAsync 把评分类变更标记为待落盘,由后台 flusher 去抖合并落盘。
// 调用方持锁。同时刷新内存摘要(列表页即时可见)并递增 rev(旧克隆检测)。
// flusher 未启动(零值 Store 的边缘用法)时退回同步落盘保语义。
func (s *Store) markDirtyAsync(ex *Exam) {
	if s.dirty == nil {
		_ = s.save(ex)
		return
	}
	s.dirty[ex.ID] = ex
	s.bumpRevLocked(ex.ID)
	if s.summaries != nil {
		s.summaries[ex.ID] = computeSummary(ex)
	}
}

// flushLoop 周期性把脏考试合并落盘;关停时冲刷一次再退出。
func (s *Store) flushLoop() {
	defer close(s.stopDone)
	t := time.NewTicker(s.flushEvery)
	defer t.Stop()
	for {
		select {
		case <-s.stopFlush:
			s.FlushAll()
			return
		case <-t.C:
			s.FlushAll()
		}
	}
}

// FlushAll 把当前所有脏考试合并落盘:快照与版本号锁内取(冻结一致状态,快照随任务携带),
// 序列化与写盘锁外做(2MB 级 exam.json 的 marshal+rename 不再霸占全局锁)。
// rev 校验堵住「旧克隆覆盖新同步写」:克隆之后若有新变更发生(rev 已变),本克隆作废留待下轮
// —— 否则旧状态会把刚落盘的新状态顶回去。脏标记保持到写盘成功才摘除(脏考试被
// evictLocked 钉住,不存在「摘脏后被驱逐」的窗口);写盘期间被删除的考试,写完复核后清理目录。
func (s *Store) FlushAll() {
	type job struct {
		id    string
		snap  *Exam
		sm    *ExamSummary
		revAt uint64
	}
	s.mu.Lock()
	if len(s.dirty) == 0 {
		s.mu.Unlock()
		return
	}
	var jobs []job
	for id, ex := range s.dirty {
		if _, ok := s.exams[id]; !ok {
			delete(s.dirty, id) // 已删除:丢弃,不再写盘
			continue
		}
		snap := ex.snapshot()
		jobs = append(jobs, job{id: id, snap: snap, sm: computeSummary(snap), revAt: s.rev[id]})
	}
	s.mu.Unlock()
	for _, j := range jobs {
		// 序列化锁外(慢);写盘前复核 rev —— 克隆后若有新变更,旧克隆作废,下轮用新状态重写
		s.mu.Lock()
		stale := s.rev[j.id] != j.revAt
		s.mu.Unlock()
		if stale {
			continue // 脏标记仍在,下轮重试
		}
		buf, err := json.MarshalIndent(j.snap, "", "  ")
		if err != nil {
			log.Printf("序列化考试 %s 失败(下轮重试): %v", j.id, err)
			continue // 脏标记仍在
		}
		dir := filepath.Join(s.dir, j.id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			log.Printf("创建考试目录 %s 失败(下轮重试): %v", dir, err)
			continue
		}
		werr := writeFileAtomic(filepath.Join(dir, "exam.json"), buf, 0o644)
		if werr == nil {
			werr = writeSummaryFile(dir, j.sm)
		}
		s.mu.Lock()
		if _, alive := s.summaries[j.id]; !alive {
			_ = os.RemoveAll(dir) // 写盘期间被删除:清掉本写盘复活的目录
		} else if werr != nil {
			log.Printf("落盘考试 %s 失败(下轮重试): %v", j.id, werr) // 脏标记仍在,下轮重试
		} else if s.rev[j.id] == j.revAt {
			delete(s.dirty, j.id) // 落盘成功且期间无新变更:摘除脏标记
		}
		// rev 已变(写盘期间又有新变更):保持脏标记,下轮用新状态重写;盘上是稍旧状态,
		// 与去抖语义同窗口,一个周期内自愈
		s.mu.Unlock()
	}
}

// Stop 停止 flusher 并冲刷未落盘变更(优雅关停/测试收尾用)。
func (s *Store) Stop() {
	select {
	case <-s.stopFlush:
		return // 已停
	default:
	}
	close(s.stopFlush)
	<-s.stopDone
}

// getLocked 取全量考试:缓存命中直接用,未加载则从盘上懒加载(调用方持锁)。
// 首次访问的磁盘读发生在锁内(毫秒级,仅冷数据第一触),此后走缓存。
func (s *Store) getLocked(id string) (*Exam, bool) {
	if ex, ok := s.exams[id]; ok {
		s.touchLocked(id)
		return ex, true
	}
	return s.loadLocked(id)
}

func (s *Store) loadLocked(id string) (*Exam, bool) {
	b, err := os.ReadFile(filepath.Join(s.dir, id, "exam.json"))
	if err != nil {
		return nil, false
	}
	var ex Exam
	if err := json.Unmarshal(b, &ex); err != nil {
		return nil, false
	}
	if ex.ID == "" {
		ex.ID = id
	}
	migrateExam(&ex)
	s.exams[id] = &ex
	s.touchLocked(id)
	s.evictLocked()
	return &ex, true
}

func (s *Store) touchLocked(id string) {
	s.accessSeq++
	s.access[id] = s.accessSeq
}

// evictLocked 驻留上限:仅逐「干净」考试(不在脏表 = 盘上状态与内存一致,逐出零损失);
// 脏考试钉住直到 flusher 落盘。逐出只放弃缓存,数据在盘上,下次访问懒加载。
func (s *Store) evictLocked() {
	if s.cacheMax <= 0 || len(s.exams) <= s.cacheMax {
		return
	}
	type cand struct {
		id  string
		gen uint64
	}
	cs := make([]cand, 0, len(s.exams))
	for id := range s.exams {
		if s.dirty[id] != nil {
			continue // 钉住:待落盘
		}
		cs = append(cs, cand{id, s.access[id]})
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].gen < cs[j].gen })
	for _, c := range cs {
		if len(s.exams) <= s.cacheMax {
			return
		}
		delete(s.exams, c.id)
		delete(s.access, c.id)
	}
}

// sortedSummaryIDsLocked 按创建时间新→旧返回全量考试 ID(调用方持锁)。
func (s *Store) sortedSummaryIDsLocked() []string {
	type row struct {
		id  string
		at  time.Time
		idx int
	}
	i := 0
	rows := make([]row, 0, len(s.summaries))
	for id, sm := range s.summaries {
		rows = append(rows, row{id, sm.CreatedAt, i})
		i++
	}
	sort.Slice(rows, func(a, b int) bool {
		if !rows[a].at.Equal(rows[b].at) {
			return rows[a].at.After(rows[b].at)
		}
		return rows[a].idx < rows[b].idx // 同刻按 map 序稳定(与旧行为一致:map 遍历序)
	})
	out := make([]string, len(rows))
	for k, r := range rows {
		out[k] = r.id
	}
	return out
}

// migrateExam 旧版本数据升级(内存态,下次落盘自然固化):
//   - AB 卷答案键统一(2026-10-25):KeyB 曾可独立录入,但 B 卷作答入库即归一规范题序、
//     判分只看 ObjectiveKey —— 独立录入的 KeyB 对成绩从无影响。加载时对齐到共用答案键,
//     消除历史分叉值,详情展示与后续保存口径一致。
//   - 乐观锁版本号引入前的已评记录 Ver=0:按 SetGrade 的口径 ver<=0 一律拒绝,
//     不补 1 的话存量考试的改分/复核改分/手工直录会永久 409(grader 拿回的 ver
//     永远是 0,重试即死循环)。
func migrateExam(ex *Exam) {
	if ex.LayoutB != nil {
		ex.KeyB = cloneStrSlice(ex.ObjectiveKey)
	}
	for k, g := range ex.Grades {
		if g.Graded && g.Ver <= 0 {
			g.Ver = 1
			ex.Grades[k] = g
		}
	}
}

// Create 落盘一场新考试(切片 + 整卷回溯图)。
func (s *Store) Create(ne NewExam) (*Exam, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := newID()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(s.dir, id)
	if err := os.MkdirAll(filepath.Join(dir, "slices"), 0o755); err != nil {
		return nil, err
	}
	shortID := ne.ShortID // 建考入参已预发(复合码核对要在入库生效)则复用,否则现场生成
	if shortID == "" {
		shortID = s.genShortIDLocked()
	}
	ex := &Exam{
		ID:           id,
		CreatedAt:    time.Now(),
		Layout:       ne.Layout,
		ObjectiveKey: ne.Key,
		Results:      ne.Results,
		Grades:       map[string]score.Grade{},
		Threshold:    ne.Threshold,
		Preprocess:   ne.Preprocess,
		Imposition:   ne.Imposition,
		Roster:       ne.Roster,
		Assignments:  map[string]string{},
		CreatedBy:    ne.CreatedBy,
		Name:         ne.Name,
		Subject:      ne.Subject,
		ExamDate:     ne.ExamDate,
		Term:         ne.Term,
		ExamType:     ne.ExamType,
		ExamGroup:    ne.ExamGroup,
		Session:      ne.Session,
		ManualFull:   ne.ManualFull,
		ShortID:      shortID,
		LayoutB:      ne.LayoutB,
		KeyB:         ne.KeyB,
		OrderB:       ne.OrderB,
	}
	for si := range ne.Slices {
		for _, sl := range ne.Slices[si] {
			p := filepath.Join(dir, "slices", fmt.Sprintf("s%02d_q%02d.png", sl.StudentIndex, sl.QuestionIndex))
			if err := savePNGFile(p, sl.Image); err != nil {
				return nil, err
			}
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "pages"), 0o755); err != nil {
		return nil, err
	}
	if ne.PageGroups != nil { // 多页版式:按真实页号命名(第 1 页兼容旧文件名)
		for si, group := range ne.PageGroups {
			var pn []int
			if si < len(ne.Results) && ne.Results[si] != nil {
				pn = ne.Results[si].PageNos
			}
			if err := writePageGroups(filepath.Join(dir, "pages"), si+1, group, pn); err != nil {
				return nil, err
			}
		}
	} else if len(ne.Pages) > 0 {
		for si, pg := range ne.Pages {
			if pg == nil {
				continue
			}
			if err := saveJPEGFile(filepath.Join(dir, "pages", fmt.Sprintf("s%02d.jpg", si+1)), pg); err != nil {
				return nil, err
			}
		}
	}
	overlayDir := filepath.Join(dir, "overlays")
	if len(ne.Overlays) > 0 {
		if err := os.MkdirAll(overlayDir, 0o755); err != nil {
			return nil, err
		}
	}
	for si, ovs := range ne.Overlays { // 判读叠加图(异常卷/抽样卷)
		for k, data := range ovs {
			if len(data) == 0 {
				continue
			}
			if err := os.WriteFile(filepath.Join(overlayDir, overlayFileName(si+1, k, pageNoOf(ne.Results, si, k))), data, 0o644); err != nil {
				return nil, err
			}
		}
	}
	if err := s.save(ex); err != nil {
		return nil, err
	}
	s.exams[id] = ex
	s.touchLocked(id)
	s.evictLocked()
	return ex, nil
}

// Get 返回考试会话的快照(深拷贝):读路径锁外遍历与锁内写路径并发安全
// (此前返回内部指针,锁外读 map 一旦撞上写入就是进程级致命错误,见 snapshot.go)。
// 未加载的考试按需从盘上懒加载(首次访问毫秒级)。写入必须走 Store 的变更方法;
// 对快照的修改不会落盘。
func (s *Store) Get(id string) (*Exam, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return nil, false
	}
	return ex.snapshot(), true
}

// ConflictError 报告乐观锁冲突:请求携带的版本号与服务器当前不一致。
// 处理器将其映射为 409,响应携带服务器当前评分,前端提示刷新。
type ConflictError struct {
	Current score.Grade
	Msg     string
}

func (e *ConflictError) Error() string { return e.Msg }

// maxScoreOf 返回评分目标的满分上限:小问取小问满分,整题取大题满分(未拆分缺省 10)。
func (ex *Exam) maxScoreOf(question, part int) float64 {
	spec := ex.Layout.Subjectives[question-1]
	if part > 0 && part <= len(spec.Parts) {
		return spec.Parts[part-1].Score
	}
	return score.SubjectiveMax(spec)
}

// markDirtyLocked 记录「发布后数据已变更」(调用方持锁):补传/改分/改答案/作废/指派都会触发。
// 学生端是实时口径,发布方据此收到「重新发布」信号。
func markDirtyLocked(ex *Exam) {
	if ex.Published {
		ex.Dirty = true
	}
}

// SetGrade 写入一条主观题整题评分并落盘。by 为操作者账号(审计留痕)。
// 拆分了小问的题目(版式 v3)必须走 SetGradePart 逐问评分。
// 乐观锁:目标已有「已评」记录时,请求必须携带与服务器一致的 ver(ver<=0 视为未携带,拒绝)——
// 防止批注/标记等旁路路径以旧分静默覆盖他人刚改的分。首次评分无需 ver。
// 分数越界(负分或超过满分)直接拒绝 —— 评分颗粒度修复的服务端兜底。
// 返回写入后的新版本号(前端回填本地 ver,后续批注/改分才能带上)。
func (s *Store) SetGrade(id string, student, question int, g score.Grade, by string, ver int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return 0, fmt.Errorf("考试 %s 不存在", id)
	}
	if student < 1 || student > len(ex.Results) {
		return 0, fmt.Errorf("学生序号 %d 越界(共 %d 卷)", student, len(ex.Results))
	}
	if question < 1 || question > len(ex.Layout.Subjectives) {
		return 0, fmt.Errorf("主观题序号 %d 越界(共 %d 道)", question, len(ex.Layout.Subjectives))
	}
	if parts := len(ex.Layout.Subjectives[question-1].Parts); parts > 0 {
		return 0, fmt.Errorf("第 %d 题已拆分为 %d 个小问,请逐小问评分(part 参数)", question, parts)
	}
	max := ex.maxScoreOf(question, 0)
	if g.Score < -0.001 || g.Score > max+0.001 {
		return 0, fmt.Errorf("分数 %.1f 超出范围(0 ~ 满分 %g)", g.Score, max)
	}
	key := score.GradeKey(student, question)
	verb := "评分"
	if old, exists := ex.Grades[key]; exists && old.Graded {
		if ver <= 0 || old.Ver != ver {
			return 0, &ConflictError{Current: old, Msg: fmt.Sprintf("该卷刚被他人改过(当前 %g 分),请刷新后重试", old.Score)}
		}
		if old.Score != g.Score {
			verb = fmt.Sprintf("改分(%.1f → %.1f)", old.Score, g.Score)
		} else if !g.Graded {
			verb = "撤销评分"
		}
		g.Ver = old.Ver + 1
	} else {
		g.Ver = 1
	}
	g.By = by
	ex.Grades[key] = g
	markDirtyLocked(ex)
	ex.log(by, "setGrade", fmt.Sprintf("第 %d 卷 主观题 %d:%s %.1f 分", student, question, verb, g.Score))
	s.markDirtyAsync(ex) // 评分类热路径:去抖落盘(写放大摊平),见 Store 注释
	return g.Ver, nil
}

// SetGradePart 写入一条小问评分(版式 v3 拆分题):大题总分由统分层自动求和。
// 乐观锁口径与 SetGrade 一致(已评过的小问必须带匹配 ver);分数越界拒绝。
func (s *Store) SetGradePart(id string, student, question, part int, g score.Grade, by string, ver int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return 0, fmt.Errorf("考试 %s 不存在", id)
	}
	if student < 1 || student > len(ex.Results) {
		return 0, fmt.Errorf("学生序号 %d 越界(共 %d 卷)", student, len(ex.Results))
	}
	if question < 1 || question > len(ex.Layout.Subjectives) {
		return 0, fmt.Errorf("主观题序号 %d 越界(共 %d 道)", question, len(ex.Layout.Subjectives))
	}
	parts := len(ex.Layout.Subjectives[question-1].Parts)
	if parts == 0 {
		return 0, fmt.Errorf("第 %d 题未拆分小问,应整题评分", question)
	}
	if part < 1 || part > parts {
		return 0, fmt.Errorf("小问序号 %d 越界(共 %d 问)", part, parts)
	}
	max := ex.maxScoreOf(question, part)
	if g.Score < -0.001 || g.Score > max+0.001 {
		return 0, fmt.Errorf("分数 %.1f 超出范围(0 ~ 小问满分 %g)", g.Score, max)
	}
	key := score.GradePartKey(student, question, part)
	verb := "评分"
	if old, exists := ex.Grades[key]; exists && old.Graded {
		if ver <= 0 || old.Ver != ver {
			return 0, &ConflictError{Current: old, Msg: fmt.Sprintf("该小问刚被他人改过(当前 %g 分),请刷新后重试", old.Score)}
		}
		if old.Score != g.Score {
			verb = fmt.Sprintf("改分(%.1f → %.1f)", old.Score, g.Score)
		} else if !g.Graded {
			verb = "撤销评分"
		}
		g.Ver = old.Ver + 1
	} else {
		g.Ver = 1
	}
	g.By = by
	ex.Grades[key] = g
	markDirtyLocked(ex)
	label := ex.Layout.Subjectives[question-1].Parts[part-1].Label
	ex.log(by, "setGrade", fmt.Sprintf("第 %d 卷 主观题 %d 小问%s:%s %.1f 分", student, question, label, verb, g.Score))
	s.markDirtyAsync(ex) // 评分类热路径:去抖落盘
	return g.Ver, nil
}

// SetObjectiveKey 修正客观题参考答案并落盘(答案键录错时的补救,自动触发全班重统)。
// AB 卷两卷判分共用规范题号答案键(B 卷作答入库时已按题序归一,判分只看 ObjectiveKey):
// variant="B" 只是另一个录入视图,保存后与 A 卷同步生效并保持 KeyB ≡ ObjectiveKey;
// 非 AB 考试传 "B" 报错。
func (s *Store) SetObjectiveKey(id string, key []string, by string, variant string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return fmt.Errorf("考试 %s 不存在", id)
	}
	if variant == "B" && ex.LayoutB == nil {
		return fmt.Errorf("本场考试未配置 B 卷版式,无 B 卷答案可修正")
	}
	label := "客观题参考答案"
	if variant == "B" {
		label = "B 卷客观题参考答案(与 A 卷共用规范答案键)"
	}
	if len(key) != len(ex.ObjectiveKey) {
		return fmt.Errorf("参考答案 %d 道,与本卷客观题 %d 道不一致", len(key), len(ex.ObjectiveKey))
	}
	changed := 0
	for i := range key {
		if key[i] != ex.ObjectiveKey[i] {
			changed++
		}
	}
	if changed == 0 {
		return fmt.Errorf("参考答案无变化")
	}
	ex.ObjectiveKey = cloneStrSlice(key)
	if ex.LayoutB != nil {
		ex.KeyB = cloneStrSlice(key) // 两卷共用答案键:KeyB 恒等于 ObjectiveKey
	}
	markDirtyLocked(ex)
	ex.log(by, "setKey", fmt.Sprintf("修正%s(%d 道变更),全班重统", label, changed))
	return s.save(ex)
}

// SetPublished 设置成绩发布开关(published=false 时学生/家长端不可查)。
// 发布(含重新发布)会清掉 Dirty 标记并刷新发布时间。
// SetPublishedChecked 在同一把锁内完成发布门禁检查与提交:
// 处理器先在快照上过门禁、再调 SetPublished,两步之间评分/补传/作废仍可变更 ——
// 可把"检查后又撤了一项评分"的未完卷发布出去并清除 Dirty(评审 analytics.go:102)。
// gate 在锁内对当前考试执行,返回 error 即拒绝发布。
func (s *Store) SetPublishedChecked(id string, pub bool, by string, gate func(ex *Exam) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return fmt.Errorf("考试不存在")
	}
	if pub && gate != nil {
		if err := gate(ex); err != nil {
			return err
		}
	}
	return s.setPublishedLocked(ex, pub, by)
}

func (s *Store) SetPublished(id string, pub bool, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return fmt.Errorf("考试 %s 不存在", id)
	}
	return s.setPublishedLocked(ex, pub, by)
}

// setPublishedLocked 发布/撤回(调用方持锁)。
func (s *Store) setPublishedLocked(ex *Exam, pub bool, by string) error {
	ex.Published = pub
	now := time.Now()
	if pub {
		wasDirty := ex.Dirty
		ex.PublishedAt = &now
		ex.Dirty = false
		verb := "发布成绩"
		if wasDirty {
			verb = "重新发布成绩(同步发布后变更)"
		}
		ex.log(by, "publish", verb)
	} else {
		ex.PublishedAt = nil
		ex.log(by, "unpublish", "撤回成绩发布")
	}
	return s.save(ex)
}

// log 追加一条审计记录(调用方持锁)。审计只保留最近 500 条。
func (ex *Exam) log(by, action, detail string) {
	if by == "" {
		by = "system"
	}
	ex.Audit = append(ex.Audit, AuditEntry{Time: time.Now(), By: by, Action: action, Detail: detail})
	if len(ex.Audit) > 500 {
		ex.Audit = ex.Audit[len(ex.Audit)-500:]
	}
}

// SetAssignment 人工确认某学生的考号(异常卷自愈)并落盘。by 为操作者账号。
// 查重:目标考号已被其它未作废卷占用时拒绝(防止造出同考号双卷导致统计双计);
// 名册已知时,考号必须在名册内(手滑输错考号在这里拦下)。
func (s *Store) SetAssignment(id string, student int, reg string, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return fmt.Errorf("考试 %s 不存在", id)
	}
	if student < 1 || student > len(ex.Results) {
		return fmt.Errorf("学生序号 %d 越界(共 %d 卷)", student, len(ex.Results))
	}
	if reg != "" {
		if len(ex.Roster) > 0 {
			inRoster := false
			for _, st := range ex.Roster {
				if st.Reg == reg {
					inRoster = true
					break
				}
			}
			if !inRoster {
				return fmt.Errorf("考号 %s 不在名册中,请核对(名册共 %d 人)", reg, len(ex.Roster))
			}
		}
		for i := range ex.Results {
			if i+1 == student || ex.Results[i] == nil || ex.Results[i].Voided {
				continue // 作废卷对外语义是"不存在"
			}
			if ex.AssignedReg(i+1) == reg {
				return fmt.Errorf("考号 %s 已被第 %d 卷使用;如需调整请先作废/改派那张卷", reg, i+1)
			}
		}
	}
	if ex.Assignments == nil {
		ex.Assignments = map[string]string{}
	}
	if reg == "" {
		delete(ex.Assignments, fmt.Sprintf("s%d", student))
		ex.log(by, "assign", fmt.Sprintf("撤销第 %d 卷考号指派", student))
	} else {
		ex.Assignments[fmt.Sprintf("s%d", student)] = reg
		ex.log(by, "assign", fmt.Sprintf("第 %d 卷考号指派为 %s", student, reg))
	}
	markDirtyLocked(ex)
	return s.save(ex)
}

// Delete 删除考试及其全部数据。
// 先删盘再删内存:Windows 下文件被占用时 RemoveAll 半途失败,若内存先删,
// 半残目录里的 exam.json 会在重启后让考试"复活"(可见但缺切片/缺卷)。
// 删盘失败时保留内存条目并报错,操作员解除占用后重试即可。
func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.summaries[id]; !ok {
		return fmt.Errorf("考试 %s 不存在", id)
	}
	if err := os.RemoveAll(filepath.Join(s.dir, id)); err != nil {
		return fmt.Errorf("删除考试数据失败(文件被其它程序占用?): %w", err)
	}
	delete(s.exams, id)
	delete(s.summaries, id)
	delete(s.dirty, id) // 挂起的去抖落盘一并撤销(在途写盘由 FlushAll 写后复核兜底)
	delete(s.access, id)
	delete(s.rev, id)
	delete(s.leases, id) // 阅卷租约随考试一并清空(内存会话态,见 lease.go)
	return nil
}

// VisitSummaries 锁内只读遍历全量摘要(创建时间新→旧):考试列表/我的任务/学生端列表/
// 年级总表的粗筛主路径 —— 不触发任何全量加载,内存口径 = 全量摘要。
// fn 只能读 *ExamSummary、不得保留指针,也不得再进入会拿 s.mu 的 Store 方法。
func (s *Store) VisitSummaries(fn func(*ExamSummary)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range s.sortedSummaryIDsLocked() {
		if sm := s.summaries[id]; sm != nil {
			fn(sm)
		}
	}
}

// VisitExams 全量流式遍历(创建时间新→旧):缓存命中取快照,未加载的逐场从盘读、
// 用完即弃(不进缓存,不污染工作集)。供工作量统计这类必须看全量评分的低频页;
// 内存 O(单场),时延 O(考试总数 × 单场读取)。fn 返回 false 提前终止。
func (s *Store) VisitExams(fn func(*Exam) bool) {
	s.mu.Lock()
	ids := s.sortedSummaryIDsLocked()
	s.mu.Unlock()
	for _, id := range ids {
		s.mu.Lock()
		var snap *Exam
		if live, ok := s.exams[id]; ok {
			snap = live.snapshot()
		} else {
			b, err := os.ReadFile(filepath.Join(s.dir, id, "exam.json"))
			if err == nil {
				var ex Exam
				if json.Unmarshal(b, &ex) == nil {
					if ex.ID == "" {
						ex.ID = id
					}
					migrateExam(&ex)
					snap = (&ex).snapshot()
				}
			}
		}
		s.mu.Unlock()
		if snap == nil {
			continue // 盘上缺失/损坏:跳过,与启动口径一致
		}
		if !fn(snap) {
			return
		}
	}
}

// SetTask 分配阅卷任务:主观题 question(1-based)→ 教师账号(teacher 为空表示撤销)。
func (s *Store) SetTask(id string, question int, teacher string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return fmt.Errorf("考试 %s 不存在", id)
	}
	if question < 1 || question > len(ex.Layout.Subjectives) {
		return fmt.Errorf("主观题序号 %d 越界", question)
	}
	if ex.Tasks == nil {
		ex.Tasks = map[string]string{}
	}
	k := fmt.Sprintf("q%d", question)
	if teacher == "" {
		delete(ex.Tasks, k)
	} else {
		ex.Tasks[k] = teacher
	}
	ex.TaskMode = "question"
	return s.save(ex)
}

// SetClassTask 按班分配主观题阅卷:班级 → 教师账号(班主任改本班)。
// teacher 为空表示撤销该班分配。与按题分配共用同一场考试,由 TaskMode 标明主模式。
func (s *Store) SetClassTask(id, class, teacher, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return fmt.Errorf("考试 %s 不存在", id)
	}
	if class == "" {
		return fmt.Errorf("班级不能为空")
	}
	if ex.ClassTasks == nil {
		ex.ClassTasks = map[string]string{}
	}
	verb := "分配"
	if teacher == "" {
		delete(ex.ClassTasks, class)
		verb = "撤销"
	} else {
		ex.ClassTasks[class] = teacher
	}
	ex.TaskMode = "class"
	ex.log(by, "setClassTask", fmt.Sprintf("%s班级 %s 的主观题阅卷任务 → %s", verb, class, teacher))
	return s.save(ex)
}

// SetRooms 保存考场编排方案(生成或整体重排)。
func (s *Store) SetRooms(id string, plan *RoomPlan, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return fmt.Errorf("考试 %s 不存在", id)
	}
	ex.Rooms = plan
	ex.log(by, "setRooms", fmt.Sprintf("考场编排:%d 个考场,每场 %d 人,%s", len(plan.Rooms), plan.Size, plan.Group))
	return s.save(ex)
}

// MutateRooms 在锁内微调考场方案(座位对调/监考指派),fn 返回操作描述用于审计。
func (s *Store) MutateRooms(id string, by string, fn func(*RoomPlan) (string, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return fmt.Errorf("考试 %s 不存在", id)
	}
	if ex.Rooms == nil {
		return fmt.Errorf("尚未生成考场编排")
	}
	detail, err := fn(ex.Rooms)
	if err != nil {
		return err
	}
	ex.log(by, "mutateRooms", detail)
	return s.save(ex)
}

// PageDir 返回整卷回溯图所在目录。
func (s *Store) PageDir(id string) string {
	return filepath.Join(s.dir, id, "pages")
}

// OverlayDir 返回判读叠加图所在目录。
func (s *Store) OverlayDir(id string) string {
	return filepath.Join(s.dir, id, "overlays")
}

// ApplyKeySheet 从教师答案卡(考号全 9 的约定卷,见 appendStudent 的拦截)录入
// 客观题参考答案。已有参考答案且与卡不一致时不覆盖 —— 返回 applied=false 与差异
// 题数,交教师在「客观题参考答案」里手动核对(open-mcr 的教训:答案卡判错一位
// 就静默变成学生卡;这里宁可不上效也不静默覆盖)。AB 卷共用规范答案键,同此同步。
// 返回 (是否录入, 与现有答案的差异数, 错误)。
func (s *Store) ApplyKeySheet(id string, key []string, by string) (bool, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return false, 0, fmt.Errorf("考试 %s 不存在", id)
	}
	if len(key) != len(ex.ObjectiveKey) {
		return false, 0, fmt.Errorf("答案卡 %d 道,与本卷客观题 %d 道不一致", len(key), len(ex.ObjectiveKey))
	}
	nonEmpty := 0
	diff := 0
	for i, a := range key {
		if a != "" {
			nonEmpty++
		}
		if a != ex.ObjectiveKey[i] {
			diff++
		}
	}
	if nonEmpty == 0 {
		return false, 0, fmt.Errorf("答案卡上没有作答,拒绝作为参考答案录入")
	}
	hasExisting := false
	for _, k := range ex.ObjectiveKey {
		if k != "" {
			hasExisting = true
			break
		}
	}
	if hasExisting && diff > 0 {
		return false, diff, nil
	}
	if hasExisting { // 完全一致:无需变更
		return false, 0, nil
	}
	ex.ObjectiveKey = cloneStrSlice(key)
	if ex.LayoutB != nil {
		ex.KeyB = cloneStrSlice(key) // 两卷共用答案键:KeyB 恒等于 ObjectiveKey
	}
	markDirtyLocked(ex)
	ex.log(by, "keySheet", fmt.Sprintf("从答案卡录入参考答案(%d 题作答)", nonEmpty))
	return true, 0, s.save(ex)
}

// pageFileName 整卷回溯图文件名:第 1 页兼容旧名 sNN.jpg;第 pageNo(>1)页用真实页号
// sNN_p{页号}.jpg(页号未知时退回到达位置 pos+1)。按真实页号命名后,缺页残卷的
// 第 2 张图不再冒充第 2 页,卷种重读/跨批合并都能对上版式。
func pageFileName(student, pos, pageNo int) string {
	if pos == 0 {
		return fmt.Sprintf("s%02d.jpg", student)
	}
	p := pageNo
	if p <= 1 {
		p = pos + 1 // 页号未知/单页:按到达位置(旧语义)
	}
	return fmt.Sprintf("s%02d_p%02d.jpg", student, p)
}

// overlayFileName 判读叠加图文件名,与整卷回溯图同构(sNN.png / sNN_p{页号}.png)。
func overlayFileName(student, pos, pageNo int) string {
	if pos == 0 {
		return fmt.Sprintf("s%02d.png", student)
	}
	p := pageNo
	if p <= 1 {
		p = pos + 1
	}
	return fmt.Sprintf("s%02d_p%02d.png", student, p)
}

// pageNoOf 取第 si 个结果组第 k 页的真实页号(越界安全)。
func pageNoOf(results []*omr.Result, si, k int) int {
	if si < len(results) && results[si] != nil && k < len(results[si].PageNos) {
		return results[si].PageNos[k]
	}
	return 0
}

// writePageGroups 落盘一组的整卷回溯图;pageNos 与 group 按到达序对齐(可为 nil)。
func writePageGroups(pageDir string, student int, group []*image.Gray, pageNos []int) error {
	for k, pg := range group {
		if pg == nil {
			continue
		}
		var pn int
		if k < len(pageNos) {
			pn = pageNos[k]
		}
		if err := saveJPEGFile(filepath.Join(pageDir, pageFileName(student, k, pn)), pg); err != nil {
			return err
		}
	}
	return nil
}

// AppendScans 补传扫描件(批量扫描会话/断点续传的核心):把新建考之后又扫完的一批卷
// 续接到既有会话——结果按现有卷序追加,切片与整卷回溯图落盘,学生号接着排。
// oldBase 是调用方判读时看到的存量卷数;若期间有并发写入,这里在锁内按实际 base
// 平移切片/页图的卷号,消除"锁外读 base"竞态。写入失败回滚:不留半截数据。
// 返回追加后的总卷数。
func (s *Store) AppendScans(id, by string, oldBase int, results []*omr.Result, slices [][]omr.Slice, pageGroups [][]*image.Gray, pageNos [][]int, overlays [][][]byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return 0, fmt.Errorf("考试 %s 不存在", id)
	}
	dir := filepath.Join(s.dir, id)
	sliceDir := filepath.Join(dir, "slices")
	if err := os.MkdirAll(sliceDir, 0o755); err != nil {
		return 0, err
	}
	base := len(ex.Results)
	if delta := base - oldBase; delta != 0 {
		for _, sls := range slices {
			for i := range sls {
				sls[i].StudentIndex += delta
			}
		}
	}
	// 落盘失败回滚:除卷列表与已写文件外,审计日志与 Dirty 标记一并还原,
	// 否则内存态留着"补传成功"的痕迹(有变更提示/审计记录)而磁盘没有对应数据。
	auditBefore, dirtyBefore := ex.Audit, ex.Dirty
	var written []string
	cleanup := func() {
		for _, p := range written {
			_ = os.Remove(p)
		}
	}
	for _, sls := range slices {
		for _, sl := range sls {
			p := filepath.Join(sliceDir, fmt.Sprintf("s%02d_q%02d.png", sl.StudentIndex, sl.QuestionIndex))
			if err := savePNGFile(p, sl.Image); err != nil {
				cleanup()
				return 0, err
			}
			written = append(written, p)
		}
	}
	overlayDir := filepath.Join(dir, "overlays")
	if len(overlays) > 0 {
		if err := os.MkdirAll(overlayDir, 0o755); err != nil {
			cleanup() // 建目录失败也清已写切片:不留无对应答卷的孤儿文件(评审 store.go:1253)
			return 0, err
		}
	}
	for si, ovs := range overlays { // 判读叠加图(异常卷/抽样卷);学生号按并发平移后的 base 对齐
		for k, data := range ovs {
			if len(data) == 0 {
				continue
			}
			fp := filepath.Join(overlayDir, overlayFileName(base+si+1, k, pageNoOf(results, si, k)))
			written = append(written, fp) // 先登记后写:写一半失败也能被统一清理(评审 store.go:1253)
			if err := os.WriteFile(fp, data, 0o644); err != nil {
				cleanup()
				return 0, err
			}
		}
	}
	if len(pageGroups) > 0 {
		pageDir := filepath.Join(dir, "pages")
		if err := os.MkdirAll(pageDir, 0o755); err != nil {
			cleanup()
			return 0, err
		}
		for i, group := range pageGroups {
			var pn []int
			if i < len(pageNos) {
				pn = pageNos[i]
			}
			for k, pg := range group {
				if pg == nil {
					continue
				}
				var p1 int
				if k < len(pn) {
					p1 = pn[k]
				}
				p := filepath.Join(pageDir, pageFileName(base+i+1, k, p1))
				if err := saveJPEGFile(p, pg); err != nil {
					cleanup()
					return 0, err
				}
				written = append(written, p)
			}
		}
	}
	ex.Results = append(ex.Results, results...)
	markDirtyLocked(ex)
	ex.log(by, "appendScans", fmt.Sprintf("补传扫描件 %d 卷,共 %d 卷", len(results), len(ex.Results)))
	if err := s.save(ex); err != nil {
		ex.Results = ex.Results[:base] // 回滚内存,避免与磁盘分叉
		// 审计窗口整体还原:500 条上限截断场景下按长度截会留下含失败补传的新窗口
		//(评审 store.go:1303)
		ex.Audit = auditBefore
		ex.Dirty = dirtyBefore
		cleanup()
		return 0, err
	}
	return len(ex.Results), nil
}

// ReplaceResult 跨批残卷合并:用合并后的新卷原地替换第 student 卷(卷号不变,
// 已评分数天然保留迁移),重写其切片与整卷图。res.PageNos 提供真实页号。
func (s *Store) ReplaceResult(id string, student int, res *omr.Result, slices []omr.Slice, pages []*image.Gray, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return fmt.Errorf("考试 %s 不存在", id)
	}
	if student < 1 || student > len(ex.Results) {
		return fmt.Errorf("学生序号 %d 越界(共 %d 卷)", student, len(ex.Results))
	}
	dir := filepath.Join(s.dir, id)
	sliceDir := filepath.Join(dir, "slices")
	// 先清旧文件(切片 + 整卷图),再写新文件;任何一步失败把内存留在原状。
	old := ex.Results[student-1]
	pat := fmt.Sprintf("s%02d_", student)
	if entries, err := os.ReadDir(sliceDir); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), pat) {
				_ = os.Remove(filepath.Join(sliceDir, e.Name()))
			}
		}
	}
	if entries, err := os.ReadDir(filepath.Join(dir, "pages")); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), pat) {
				_ = os.Remove(filepath.Join(dir, "pages", e.Name()))
			}
		}
	}
	// 旧判读叠加图一并失效(评审 store.go:1357):残卷阶段生成的 sNN.png / sNN_pKK.png
	// 不清理会被按"文件存在即返回"继续给出,复核人员看到的是被替换前的卷面
	if entries, err := os.ReadDir(filepath.Join(dir, "overlays")); err == nil {
		exact := fmt.Sprintf("s%02d.png", student)
		for _, e := range entries {
			if e.Name() == exact || strings.HasPrefix(e.Name(), pat) {
				_ = os.Remove(filepath.Join(dir, "overlays", e.Name()))
			}
		}
	}
	for _, sl := range slices {
		p := filepath.Join(sliceDir, fmt.Sprintf("s%02d_q%02d.png", sl.StudentIndex, sl.QuestionIndex))
		if err := savePNGFile(p, sl.Image); err != nil {
			return err
		}
	}
	if len(pages) > 0 {
		pageDir := filepath.Join(dir, "pages")
		if err := os.MkdirAll(pageDir, 0o755); err != nil {
			return err
		}
		if err := writePageGroups(pageDir, student, pages, res.PageNos); err != nil {
			return err
		}
	}
	ex.Results[student-1] = res
	// 残卷告警已人工接受的标记随替换清理(新卷若仍缺页会重新挂告警)
	if ex.Acked != nil {
		delete(ex.Acked, fmt.Sprintf("s%d", student))
	}
	markDirtyLocked(ex)
	detail := fmt.Sprintf("第 %d 卷(考号 %s)跨批合并残卷:%d 页 → %d 页", student, res.RegNumber, len(old.PageNos), len(res.PageNos))
	ex.log(by, "replaceResult", detail)
	return s.save(ex)
}

// SetSheetAck 残卷告警人工接受/撤销:接受后该卷不再阻塞「异常待处理」阶段
// (操作员已线下核对该生各页;真正修复=整份重扫自动合并,或作废)。
// pages 非空时校验操作员核对过的页数与当前盘上页数一致 —— 补传在确认写入前
// 替换了同一卷位(ReplaceResult 会清 Acked)时,旧确认不得写回新卷(评审 lifecycle.go:74)。
func (s *Store) SetSheetAck(id string, student int, ack bool, by string, pages *int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return fmt.Errorf("考试 %s 不存在", id)
	}
	if student < 1 || student > len(ex.Results) {
		return fmt.Errorf("学生序号 %d 越界(共 %d 卷)", student, len(ex.Results))
	}
	if pages != nil {
		cur := len(sheetPageNos(filepath.Join(s.dir, id, "pages"), student))
		if cur != *pages {
			return fmt.Errorf("该卷已被补传替换(现 %d 页,核对时 %d 页),请刷新后重新核对", cur, *pages)
		}
	}
	if ex.Acked == nil {
		ex.Acked = map[string]bool{}
	}
	k := fmt.Sprintf("s%d", student)
	if ack == ex.Acked[k] {
		return fmt.Errorf("接受状态无变化")
	}
	if ack {
		ex.Acked[k] = true
	} else {
		delete(ex.Acked, k)
	}
	verb := "接受残卷(已人工核对页序)"
	if !ack {
		verb = "撤销接受残卷"
	}
	ex.log(by, "ackSheet", fmt.Sprintf("第 %d 卷(考号 %s)%s", student, ex.AssignedReg(student), verb))
	return s.save(ex)
}

// ClearFlagMarks 清除某卷某题的 ⚑ 待复核标记(整题键 + 全部小问键),分数保持不变。
// 版本号自增:打开中的阅卷页再提交会 409,强制其拉取最新状态。
func (s *Store) ClearFlagMarks(id string, student, question int, by string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return 0, fmt.Errorf("考试 %s 不存在", id)
	}
	// 题号越界会在 Subjectives[question-1] 处 panic:先拒绝(评审 store.go:1421)
	if student < 1 || student > len(ex.Results) || question < 1 || question > len(ex.Layout.Subjectives) {
		return 0, fmt.Errorf("卷号或题号越界(共 %d 卷、%d 道主观题)", len(ex.Results), len(ex.Layout.Subjectives))
	}
	cleared := 0
	bump := func(key string) {
		g, exists := ex.Grades[key]
		if !exists || g.Mark != "flag" {
			return
		}
		g.Mark = ""
		g.Ver++
		ex.Grades[key] = g
		cleared++
	}
	bump(score.GradeKey(student, question))
	for pi := 1; pi <= len(ex.Layout.Subjectives[question-1].Parts); pi++ {
		bump(score.GradePartKey(student, question, pi))
	}
	if cleared == 0 {
		return 0, fmt.Errorf("该卷该题没有 ⚑ 标记")
	}
	ex.log(by, "clearFlag", fmt.Sprintf("清除第 %d 卷主观题 %d 的 ⚑ 待复核标记(%d 处)", student, question, cleared))
	s.markDirtyAsync(ex) // 复核改分同属阅卷会话热路径:去抖落盘
	return cleared, nil
}

// NextShortID 预发一个考试短号(建考时复合码核对要在入库前生效;Create 会复用它)。
func (s *Store) NextShortID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.genShortIDLocked()
}

// AppendManual 手工补录一名学生(漏扫/答题卡作废的补救语义):
// reg 为考号,absent 标记缺考(不计入统计),answers 为手工录入的客观题作答(可缺省)。
// 返回该生的卷号(1-based,主观题评分键沿用 s{卷号}-q{题号})。
func (s *Store) AppendManual(id, reg string, absent bool, answers []string, by string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return 0, fmt.Errorf("考试 %s 不存在", id)
	}
	if reg == "" {
		return 0, fmt.Errorf("考号不能为空")
	}
	// 查重:作废卷对外语义是"不存在"(先作废坏卷再补录是最自然的顺序,不能被死卷挡住)
	for i := range ex.Results {
		res := ex.Results[i]
		if res == nil || res.Voided {
			continue
		}
		if ex.AssignedReg(i+1) == reg {
			return 0, fmt.Errorf("考号 %s 已有答卷(第 %d 卷),无需补录", reg, i+1)
		}
	}
	if len(answers) > len(ex.ObjectiveKey) {
		return 0, fmt.Errorf("补录作答 %d 道,超出本卷客观题 %d 道", len(answers), len(ex.ObjectiveKey))
	}
	ans := make([]string, len(ex.ObjectiveKey))
	copy(ans, answers)
	ex.Results = append(ex.Results, &omr.Result{RegNumber: reg, RegValid: true, Answers: ans, Absent: absent, Manual: true})
	student := len(ex.Results)
	markDirtyLocked(ex)
	action, detail := "补录答卷", fmt.Sprintf("手工补录考号 %s(第 %d 卷,客观题 %d 道手输)", reg, student, len(answers))
	if absent {
		action, detail = "补录缺考", fmt.Sprintf("手工登记缺考:考号 %s(第 %d 卷)", reg, student)
	}
	ex.log(by, action, detail)
	return student, s.save(ex)
}

// SetAbsent 标记/取消某卷缺考(答题卡作废、判定缺考的补救语义)。
// 缺考卷保留卷位与考号对齐,但不计入统计、排名与选项分布。
func (s *Store) SetAbsent(id string, student int, absent bool, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return fmt.Errorf("考试 %s 不存在", id)
	}
	if student < 1 || student > len(ex.Results) {
		return fmt.Errorf("学生序号 %d 越界(共 %d 卷)", student, len(ex.Results))
	}
	res := ex.Results[student-1]
	if res == nil {
		return fmt.Errorf("学生序号 %d 不可用", student)
	}
	if res.Absent == absent {
		return fmt.Errorf("第 %d 卷缺考标记无变化", student)
	}
	res.Absent = absent
	verb := "标记缺考"
	if !absent {
		verb = "取消缺考"
	}
	markDirtyLocked(ex)
	ex.log(by, "setAbsent", fmt.Sprintf("第 %d 卷(考号 %s)%s", student, ex.AssignedReg(student), verb))
	return s.save(ex)
}

// SetManualRow 手工成绩科目直录:缺考登记与成绩写入在同一把锁内先全量校验、再统一应用 ——
// 行内变更要么一起成功要么一起失败。此前处理器先 SetAbsent 后 SetGrade,提交
// absent+超满分时缺考已生效而成绩被拒,一行出现半提交(评审 manual.go:140)。
// ver>0 时要求与当前评分版本一致(乐观锁,防止教师基于旧编辑覆盖他人新分;
// 首次录分 ver=0,评审 manual.go:149)。返回写入后的版本号。
func (s *Store) SetManualRow(id string, student int, scoreVal *float64, absent *bool, by string, ver int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return 0, fmt.Errorf("考试 %s 不存在", id)
	}
	if student < 1 || student > len(ex.Results) {
		return 0, fmt.Errorf("学生序号 %d 越界(共 %d 卷)", student, len(ex.Results))
	}
	res := ex.Results[student-1]
	if res == nil {
		return 0, fmt.Errorf("学生序号 %d 不可用", student)
	}
	key := score.GradeKey(student, manualScoreQuestion)
	if scoreVal != nil {
		max := ex.maxScoreOf(manualScoreQuestion, 0)
		if *scoreVal < -0.001 || *scoreVal > max+0.001 {
			return 0, fmt.Errorf("分数 %.1f 超出范围(0 ~ 满分 %g)", *scoreVal, max)
		}
		if old, exists := ex.Grades[key]; exists && old.Graded {
			if ver <= 0 || old.Ver != ver {
				return 0, &ConflictError{Current: old,
					Msg: fmt.Sprintf("该生成绩刚被他人修改(当前 %g 分),请刷新后重试", old.Score)}
			}
		}
	}
	// 应用段:缺考标记走同步落盘(结构变更),成绩随同一份快照一并持久化
	if absent != nil && res.Absent != *absent {
		res.Absent = *absent
		verb := "标记缺考"
		if !*absent {
			verb = "取消缺考"
		}
		markDirtyLocked(ex)
		ex.log(by, "setAbsent", fmt.Sprintf("第 %d 卷(考号 %s)%s", student, ex.AssignedReg(student), verb))
	}
	if scoreVal != nil {
		g := score.Grade{Score: *scoreVal, Graded: true, By: by}
		if old, exists := ex.Grades[key]; exists && old.Graded {
			g.Ver = old.Ver + 1
		} else {
			g.Ver = 1
		}
		ex.Grades[key] = g
		markDirtyLocked(ex)
		ex.log(by, "manualRow", fmt.Sprintf("第 %d 卷(考号 %s)直录 %.1f 分", student, ex.AssignedReg(student), *scoreVal))
		if err := s.save(ex); err != nil {
			return 0, err
		}
		s.markDirtyAsync(ex) // 与评分热路径同一去抖口径
		return g.Ver, nil
	}
	return 0, s.save(ex)
}

// SetVoid 作废/恢复某张卷(卷生命周期:重扫替换后弃用旧卷、重复卷裁决保留其一)。
// 作废卷不进报告/统计/阅卷队列,卷位与评分键保留 —— 恢复即原样回归。
func (s *Store) SetVoid(id string, student int, voided bool, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return fmt.Errorf("考试 %s 不存在", id)
	}
	if student < 1 || student > len(ex.Results) {
		return fmt.Errorf("学生序号 %d 越界(共 %d 卷)", student, len(ex.Results))
	}
	res := ex.Results[student-1]
	if res == nil {
		return fmt.Errorf("学生序号 %d 不可用", student)
	}
	if res.Voided == voided {
		return fmt.Errorf("第 %d 卷作废状态无变化", student)
	}
	res.Voided = voided
	verb := "作废"
	if !voided {
		verb = "恢复"
	}
	markDirtyLocked(ex)
	ex.log(by, "setVoid", fmt.Sprintf("第 %d 卷(考号 %s)%s", student, ex.AssignedReg(student), verb))
	return s.save(ex)
}

// genShortIDLocked 生成全库唯一的 4 位数字考试短号(AB 卷复合码前缀;调用方须持锁)。
func (s *Store) genShortIDLocked() string {
	if s.shortSeq == 0 {
		s.shortSeq = 1000
	}
	for s.shortSeq < 10000 {
		cand := fmt.Sprintf("%04d", s.shortSeq)
		s.shortSeq++
		taken := false
		for _, sm := range s.summaries { // 全量口径:未加载的考试也占号(缓存只是子集)
			if sm.ShortID == cand {
				taken = true
				break
			}
		}
		if !taken {
			return cand
		}
	}
	return "" // 9000 场已满:极端情况,由建考层报错(复合码前缀生成失败)
}

// AssignVariant 人工指派卷种(AB 卷):按所指派卷种从已存矫正图重读客观题作答并归一为规范序,
// 清除暂扣标记;主观题区两版一致,切片与评分不受影响。
func (s *Store) AssignVariant(id string, student int, variant, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return fmt.Errorf("考试 %s 不存在", id)
	}
	if ex.LayoutB == nil {
		return fmt.Errorf("本场考试未配置 B 卷版式,不是 AB 卷考试")
	}
	if student < 1 || student > len(ex.Results) {
		return fmt.Errorf("学生序号 %d 越界(共 %d 卷)", student, len(ex.Results))
	}
	res := ex.Results[student-1]
	if res == nil {
		return fmt.Errorf("学生序号 %d 不可用", student)
	}
	base := &ex.Layout
	if variant == "B" {
		base = ex.LayoutB
	}
	book, err := base.BuildBook()
	if err != nil {
		return fmt.Errorf("卷版式编译失败: %w", err)
	}
	pages, pageReal := s.loadPageGroups(id, student) // 已存矫正图 + 文件名编码的真实页号
	if len(pages) > 0 {
		opt := ex.omrOptions()
		var scans []pageScan
		for k, rect := range pages {
			if rect == nil {
				continue
			}
			// 页号取文件名编码的真实页号:位置索引在中间页解码失败时会错位 ——
			// images=[p1,p3] 而 PageNos=[1,2,3] 时,第 3 页会拿第 2 页的版式重读(评审 ab.go:48)
			pageNo := pageReal[k]
			if pageNo > len(book) {
				continue
			}
			r, _, err := omr.ReadRectified(book[pageNo-1], rect, opt)
			if err != nil {
				return fmt.Errorf("按 %s 卷重读第 %d 页失败: %w", variant, pageNo, err)
			}
			scans = append(scans, pageScan{res: r, dbg: &omr.Debug{Rectified: rect}, sheet: book[pageNo-1], subOffset: subjectiveOffset(book, pageNo-1)})
		}
		if len(scans) == 0 {
			return fmt.Errorf("第 %d 卷没有可重读的矫正图", student)
		}
		merged := mergePageScans(scans, pageReal)
		answers := merged.Answers
		if variant == "B" {
			answers = reorderAnswers(answers, ex.OrderB)
		}
		res.Answers = answers
		res.Electives = merged.Electives
	}
	res.Variant = variant
	res.PendingVariant = false
	// 清掉"卷种无法识别"暂扣告警(其余告警如重答/空白卡保留)
	kept := res.Warnings[:0]
	for _, w := range res.Warnings {
		if !strings.Contains(w, "卷种无法识别") {
			kept = append(kept, w)
		}
	}
	res.Warnings = kept
	if ex.AssignVariant == nil {
		ex.AssignVariant = map[string]string{}
	}
	ex.AssignVariant[fmt.Sprintf("s%d", student)] = variant
	markDirtyLocked(ex)
	ex.log(by, "assignVariant", fmt.Sprintf("第 %d 卷(考号 %s)指派为 %s 卷并重读客观题", student, ex.AssignedReg(student), variant))
	return s.save(ex)
}

// SetMeta 更新考试元数据(名称/考试日期/学期/类型/同场分组/场次/匿名阅卷)。
// 指针字段 nil = 不变更;空串 = 清空该字段。
func (s *Store) SetMeta(id string, name, examDate, term, examType, examGroup, session *string, anonymous *bool, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return fmt.Errorf("考试 %s 不存在", id)
	}
	// 先完成全部校验再改内存状态:否则日期/场次非法返回 400 后,缓存里已写入新名称,
	// 详情与摘要会短暂不一致,且下一次成功保存会把这次被拒绝的名称一并落盘。
	if examDate != nil && *examDate != "" {
		if _, err := time.Parse("2006-01-02", *examDate); err != nil {
			return fmt.Errorf("考试日期须为 YYYY-MM-DD:%q", *examDate)
		}
	}
	if name != nil {
		ex.Name = strings.TrimSpace(*name)
	}
	if examDate != nil {
		ex.ExamDate = *examDate
	}
	if term != nil {
		ex.Term = *term
	}
	if examType != nil {
		ex.ExamType = *examType
	}
	if examGroup != nil {
		ex.ExamGroup = *examGroup
	}
	if session != nil {
		ex.Session = *session
	}
	if anonymous != nil && ex.Anonymous != *anonymous {
		ex.Anonymous = *anonymous
		ex.log(by, "setMeta", fmt.Sprintf("匿名阅卷:%v", *anonymous))
	}
	ex.log(by, "setMeta", fmt.Sprintf("更新考试元数据:名称=%s 日期=%s 学期=%s 类型=%s 分组=%s 场次=%s", ex.Name, ex.ExamDate, ex.Term, ex.ExamType, ex.ExamGroup, ex.Session))
	return s.save(ex)
}

// SetTaskDue 设置任务截止时间:key 为 "q{题号}"(按题)或 "{班级}"(按班);due 空串清除。
func (s *Store) SetTaskDue(id, key, due, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return fmt.Errorf("考试 %s 不存在", id)
	}
	if key == "" {
		return fmt.Errorf("任务 key 不能为空")
	}
	// 任务键校验(评审 lifecycle.go:169):q{N} 须落在主观题范围内,班级键须是本场
	// 实际分配过的班级任务 —— 否则保存"成功"但任务列表永不显示。空日期清除同样校验。
	if strings.HasPrefix(key, "q") {
		qn, err := strconv.Atoi(strings.TrimPrefix(key, "q"))
		if err != nil || qn < 1 || qn > len(ex.Layout.Subjectives) {
			return fmt.Errorf("任务键 %q 不存在(本场共 %d 道主观题)", key, len(ex.Layout.Subjectives))
		}
	} else if _, assigned := ex.ClassTasks[key]; !assigned {
		return fmt.Errorf("任务键 %q 不是本场已分配的班级任务", key)
	}
	if due != "" {
		if _, err := time.Parse("2006-01-02", due); err != nil {
			return fmt.Errorf("截止日期须为 YYYY-MM-DD:%q", due)
		}
	}
	if ex.TaskDue == nil {
		ex.TaskDue = map[string]string{}
	}
	if due == "" {
		delete(ex.TaskDue, key)
	} else {
		ex.TaskDue[key] = due
	}
	ex.log(by, "setTaskDue", fmt.Sprintf("任务 %s 截止时间 → %s", key, nonEmptyStr(due, "(清除)")))
	return s.save(ex)
}

// omrOptions 返回本场考试的读卡选项(二值化方式 + 持久化预处理链)。
// 重读/卷种指派/跨批合并等服务端判读路径统一从这里取参,保证逐卷配置一致。
func (ex *Exam) omrOptions() omr.Options {
	return ex.Preprocess.Options(ex.Threshold)
}

// SetKnowledge 写入逐题知识点标签(题号为 1-based 全卷序:客观在前,主观接续)。
// 布局切片走写时复制(整片重建后整体赋值),不做原地元素改写 —— Layout 与已发出的
// 快照共享底层数组,原地改会让锁外读者与本次写入构成数据竞争,快照的"不可变"约定
// 也随之失效。知识点不影响分数,不置 Dirty。
func (s *Store) SetKnowledge(id string, tags map[int]string, by string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return 0, fmt.Errorf("考试 %s 不存在", id)
	}
	nObj := len(ex.Layout.Questions)
	nQ := nObj + len(ex.Layout.Subjectives)
	for qi := range tags {
		if qi < 1 || qi > nQ {
			return 0, fmt.Errorf("题号 %d 越界(共 %d 题)", qi, nQ)
		}
	}
	changed := 0
	qs := append([]card.QuestionSpec(nil), ex.Layout.Questions...)
	for i := range qs {
		if v, ok := tags[i+1]; ok && qs[i].Knowledge != v {
			qs[i].Knowledge = v
			changed++
		}
	}
	ss := append([]card.SubjectiveSpec(nil), ex.Layout.Subjectives...)
	for i := range ss {
		if v, ok := tags[nObj+i+1]; ok && ss[i].Knowledge != v {
			ss[i].Knowledge = v
			changed++
		}
	}
	if changed == 0 {
		return 0, nil
	}
	layout := ex.Layout
	layout.Questions, layout.Subjectives = qs, ss
	if ex.LayoutB != nil { // AB 卷主观题区强制一致:知识点标签同步到 B 版式,保持两版同源
		sb := append([]card.SubjectiveSpec(nil), ex.LayoutB.Subjectives...)
		for i := range sb {
			if v, ok := tags[nObj+i+1]; ok && sb[i].Knowledge != v {
				sb[i].Knowledge = v
			}
		}
		lb := *ex.LayoutB
		lb.Subjectives = sb
		ex.LayoutB = &lb
	}
	oldLayout, oldLayoutB := ex.Layout, ex.LayoutB
	ex.Layout = layout
	ex.log(by, "setKnowledge", fmt.Sprintf("更新知识点标签(%d 处变更)", changed))
	if err := s.save(ex); err != nil {
		// 落盘失败回滚内存:否则磁盘恢复后同参重试走 changed==0 假成功,重启后标签丢失
		//(评审 knowledge.go:65)
		ex.Layout, ex.LayoutB = oldLayout, oldLayoutB
		return 0, err
	}
	return changed, nil
}

// SetScoring 写入全卷评分方案(漏选部分分/倒扣/不答计分/分节)。
// 与 SetKnowledge 同范式:布局走写时复制(整片重建后整体赋值),AB 卷同步同一
// 方案保持两版同源;审计落盘。判分在读取时经 score.Merge 现场重算,报告/导出/
// 班级逐题率自动跟随,无需缓存失效。scheme 为 nil 即恢复传统精确匹配语义。
func (s *Store) SetScoring(id string, scheme *card.ScoringScheme, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return fmt.Errorf("考试 %s 不存在", id)
	}
	if err := scheme.Validate(len(ex.Layout.Questions)); err != nil {
		return err
	}
	layout := ex.Layout
	layout.Scoring = scheme
	ex.Layout = layout
	if ex.LayoutB != nil {
		lb := *ex.LayoutB
		lb.Scoring = scheme
		ex.LayoutB = &lb
	}
	oldLayout, oldLayoutB := ex.Layout, ex.LayoutB
	ex.log(by, "setScoring", "更新评分方案")
	if err := s.save(ex); err != nil {
		ex.Layout, ex.LayoutB = oldLayout, oldLayoutB // 落盘失败回滚(与 SetKnowledge 同范式)
		return err
	}
	return nil
}

// AddAppeal 学生/家长发起成绩复核申请(仅已发布考试)。返回申请序号(1-based)。
// 拒绝口径:本场被拉黑/全校黑名单、已有待处理申请(防重复刷)、理由为空或超 200 字。
func (s *Store) AddAppeal(id, reg, reason string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return 0, fmt.Errorf("考试 %s 不存在", id)
	}
	if !ex.Published {
		return 0, fmt.Errorf("成绩尚未发布,无需复核申请")
	}
	if reg == "" {
		return 0, fmt.Errorf("账号未绑定考号")
	}
	if idx := findIndex(ex, reg); idx == 0 {
		return 0, fmt.Errorf("本次考试未找到与考号 %s 关联的答卷", reg)
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return 0, fmt.Errorf("请填写复核理由")
	}
	if n := len([]rune(reason)); n > 200 {
		return 0, fmt.Errorf("复核理由请控制在 200 字以内(当前 %d 字)", n)
	}
	if _, blocked := ex.AppealBlocked[reg]; blocked {
		return 0, fmt.Errorf("你已被限制提交本场复核申请,请联系老师")
	}
	if s.School.AppealBanned(reg) {
		return 0, fmt.Errorf("你已被限制提交复核申请,请联系老师")
	}
	for _, a := range ex.Appeals {
		if a.By == reg && a.Status == "open" {
			return 0, fmt.Errorf("你已有一条待处理的复核申请,请等待老师处理后再发起")
		}
	}
	ex.Appeals = append(ex.Appeals, Appeal{Time: time.Now(), By: reg, Reason: reason, Status: "open"})
	ex.log("student:"+reg, "appeal", fmt.Sprintf("发起成绩复核申请:%s", reason))
	if err := s.save(ex); err != nil {
		// 落盘失败回滚:内存记录残留会让磁盘恢复后的重试被"已有待处理申请"拦死
		//(评审 lifecycle.go:194)
		ex.Appeals = ex.Appeals[:len(ex.Appeals)-1]
		return 0, err
	}
	return len(ex.Appeals), nil
}

// SetAppealBlock 拉黑/解除某考号对本场考试的复核申请资格(原因可空,展示给教师用)。
func (s *Store) SetAppealBlock(id, reg string, blocked bool, reason, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return fmt.Errorf("考试 %s 不存在", id)
	}
	reg = strings.TrimSpace(reg)
	if reg == "" {
		return fmt.Errorf("考号不能为空")
	}
	reason = strings.TrimSpace(reason)
	if blocked {
		if len([]rune(reason)) > 200 {
			return fmt.Errorf("拉黑原因请控制在 200 字以内")
		}
		if ex.AppealBlocked == nil {
			ex.AppealBlocked = map[string]string{}
		}
		ex.AppealBlocked[reg] = reason
		ex.log(by, "appealBlock", fmt.Sprintf("限制考号 %s 的本场复核申请资格:%s", reg, nonEmptyStr(reason, "(无说明)")))
	} else {
		if ex.AppealBlocked != nil {
			delete(ex.AppealBlocked, reg)
		}
		ex.log(by, "appealUnblock", fmt.Sprintf("恢复考号 %s 的本场复核申请资格", reg))
	}
	if err := s.save(ex); err != nil {
		// 落盘失败回滚内存(内存/磁盘状态必须一致,同复核申请范式)
		if blocked {
			if ex.AppealBlocked != nil {
				delete(ex.AppealBlocked, reg)
			}
		} else {
			if ex.AppealBlocked == nil {
				ex.AppealBlocked = map[string]string{}
			}
			ex.AppealBlocked[reg] = reason
		}
		return err
	}
	return nil
}

// ResolveAppeal 教师裁决复核申请:回复处理结论(改分请走阅卷工作台,留痕更完整)。
func (s *Store) ResolveAppeal(id string, n int, reply, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ex, ok := s.getLocked(id)
	if !ok {
		return fmt.Errorf("考试 %s 不存在", id)
	}
	if n < 1 || n > len(ex.Appeals) {
		return fmt.Errorf("申请序号不合法")
	}
	a := &ex.Appeals[n-1]
	if a.Status == "resolved" {
		return fmt.Errorf("该申请已处理")
	}
	old := *a
	now := time.Now()
	a.Status, a.Reply, a.ResolvedBy, a.ResolvedAt = "resolved", reply, by, &now
	ex.log(by, "resolveAppeal", fmt.Sprintf("裁决考号 %s 的复核申请(第 %d 条):%s", a.By, n, nonEmptyStr(reply, "(无回复)")))
	if err := s.save(ex); err != nil {
		*a = old // 落盘失败回滚:重试不被"该申请已处理"拦住(评审 lifecycle.go:194)
		return err
	}
	return nil
}

// DupGroups 找出同考号的多份卷(重扫/重复上传后的人工裁决入口):
// 返回每个考号对应的卷号列表(1-based),仅含 ≥2 份的组;作废卷不参与。
func (ex *Exam) DupGroups() [][]int {
	byReg := map[string][]int{}
	var regs []string
	for i := range ex.Results {
		res := ex.Results[i]
		if res == nil || res.Voided {
			continue
		}
		reg := ex.AssignedReg(i + 1)
		if reg == "" {
			continue
		}
		if _, seen := byReg[reg]; !seen {
			regs = append(regs, reg)
		}
		byReg[reg] = append(byReg[reg], i+1)
	}
	var out [][]int
	for _, reg := range regs {
		if len(byReg[reg]) > 1 {
			out = append(out, byReg[reg])
		}
	}
	return out
}

// Dir 返回考试数据目录(全量打包导出用)。
func (s *Store) Dir(id string) string {
	return filepath.Join(s.dir, id)
}

// SliceDir 返回切片图所在目录。
func (s *Store) SliceDir(id string) string {
	return filepath.Join(s.dir, id, "slices")
}

// save 同步落盘一场考试(调用方持锁):exam.json + summary.json 原子写,
// 内存摘要即时刷新、rev 递增(使在途的 flusher 旧克隆作废)。关键操作专用;
// 评分类热路径走 markDirtyAsync + flusher。
func (s *Store) save(ex *Exam) error {
	dir := filepath.Join(s.dir, ex.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(ex, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(dir, "exam.json"), b, 0o644); err != nil {
		return err
	}
	s.bumpRevLocked(ex.ID)
	if s.summaries != nil {
		s.summaries[ex.ID] = computeSummary(ex)
	}
	return writeSummaryFile(dir, computeSummary(ex))
}

// writeFileAtomic 原子落盘:先写临时文件再 rename 顶替(A-2)。
// 此前直接 os.WriteFile 覆盖,断电/崩溃在写半截时 exam.json/org.json 损坏 ——
// exam.json 损坏该考试静默消失,org.json 损坏服务拒绝启动。
// rename 在 Windows 上可能撞上备份协程正持有目标文件(共享冲突),短暂重试。
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // rename 成功后 Remove 报错,无碍(纯清理)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		return err
	}
	var lastErr error
	for i := 0; i < 3; i++ {
		if lastErr = os.Rename(tmpName, path); lastErr == nil {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	// rename 反复失败(极端:目标被长持有):退回直接覆盖,保可用性
	if err := os.WriteFile(path, data, perm); err != nil {
		return lastErr
	}
	return nil
}

func newID() (string, error) {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// saveJPEGFile 保存整卷回溯图(JPEG,体积约为 PNG 的 1/5)。
func saveJPEGFile(path string, img image.Image) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := jpeg.Encode(f, img, &jpeg.Options{Quality: 88}); err != nil {
		return err
	}
	return f.Close()
}

func savePNGFile(path string, img image.Image) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		return err
	}
	return f.Close()
}
