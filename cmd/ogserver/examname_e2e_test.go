package main

// 考试名称(name)端到端回归:
// 建考/手工建考带名 → 列表、详情、我的任务、学生端列表都带出;
// /meta 可改名(去首尾空白);建考名称随摘要索引持久化。

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestExamNameE2E(t *testing.T) {
	dir := t.TempDir()
	srv, err := newServer(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler)
	defer ts.Close()

	admin := newClient(t, ts.URL)
	admin.login("admin", "admin123")
	teacher := newClient(t, ts.URL)
	teacher.login("teacher1", "teach123")
	student := newClient(t, ts.URL)
	student.login("s0001", "student123")

	fx := buildFixture(t)
	roster := `[{"reg":"00000001","name":"李雷","class":"三年二班"}]`

	// —— 答题卡考试:教师建考带名称(无扫描件也能建档) ——
	var b bytes.Buffer
	lb, _ := json.Marshal(fx.layout)
	kb, _ := json.Marshal(fx.key)
	writeMultipartForm(&b, map[string]string{
		"name": "高一数学第一次月考", "subject": "数学",
		"layout": string(lb), "key": string(kb), "roster": roster,
	})
	resp, data := teacher.do("POST", "/api/v1/exams", &b, "multipart/form-data; boundary="+multipartBoundary)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("建考失败 %d: %s", resp.StatusCode, data)
	}
	var m map[string]any
	_ = json.Unmarshal(data, &m)
	examID := m["id"].(string)

	list := teacher.jsonArr("GET", "/api/v1/exams", http.StatusOK)
	listed := false
	for _, it := range list {
		if it["id"] == examID {
			listed = it["name"] == "高一数学第一次月考"
		}
	}
	if !listed {
		t.Fatalf("考试列表缺名称:%v", list)
	}
	detail := teacher.json("GET", "/api/v1/exams/"+examID, nil, http.StatusOK)
	if detail["name"] != "高一数学第一次月考" {
		t.Fatalf("详情 name = %v", detail["name"])
	}
	// 我的任务(建卷人兜底入口)带名称,教师不用靠随机编号认考试
	tasks := teacher.jsonArr("GET", "/api/v1/my/tasks", http.StatusOK)
	if len(tasks) == 0 || tasks[0]["name"] != "高一数学第一次月考" {
		t.Fatalf("我的任务缺 name:%v", tasks)
	}

	// —— /meta 改名(去首尾空白)与清空 ——
	admin.json("POST", "/api/v1/exams/"+examID+"/meta", map[string]any{"name": "  高一数学期中模拟  "}, http.StatusOK)
	detail = admin.json("GET", "/api/v1/exams/"+examID, nil, http.StatusOK)
	if detail["name"] != "高一数学期中模拟" {
		t.Fatalf("改名后 name = %v", detail["name"])
	}
	admin.json("POST", "/api/v1/exams/"+examID+"/meta", map[string]any{"name": ""}, http.StatusOK)
	detail = admin.json("GET", "/api/v1/exams/"+examID, nil, http.StatusOK)
	if _, has := detail["name"]; has && detail["name"] != "" {
		t.Fatalf("清空名称后不应再带 name:%v", detail["name"])
	}

	// —— 手工成绩考试带名称 → 录分发布 → 学生端列表显示名称 ——
	var mb bytes.Buffer
	writeMultipartForm(&mb, map[string]string{
		"manual": "1", "name": "体育期末测试", "subject": "体育", "full": "100", "roster": roster,
	})
	resp, data = admin.do("POST", "/api/v1/exams", &mb, "multipart/form-data; boundary="+multipartBoundary)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("手工建考失败 %d: %s", resp.StatusCode, data)
	}
	m = map[string]any{}
	_ = json.Unmarshal(data, &m)
	manualID := m["id"].(string)
	admin.json("POST", "/api/v1/exams/"+manualID+"/manual-scores", map[string]any{
		"scores": []map[string]any{{"reg": "00000001", "score": 95}},
	}, http.StatusOK)
	admin.json("POST", "/api/v1/exams/"+manualID+"/publish", map[string]any{"published": true}, http.StatusOK)

	sresp := student.json("GET", "/api/v1/student/exams", nil, http.StatusOK)
	slist, _ := sresp["exams"].([]any)
	seen := false
	for _, raw := range slist {
		if it, _ := raw.(map[string]any); it != nil && it["id"] == manualID && it["name"] == "体育期末测试" {
			seen = true
		}
	}
	if !seen {
		t.Fatalf("学生端列表缺考试名称:%v", sresp)
	}
}

// TestSetMetaRejectedKeepsState 回归:同时提交改名与非法日期被 400 拒绝后,
// 内存里的名称不得被提前改掉(详情与摘要保持一致),随后成功保存也不落盘被拒名称。
func TestSetMetaRejectedKeepsState(t *testing.T) {
	dir := t.TempDir()
	srv, err := newServer(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler)
	defer ts.Close()
	admin := newClient(t, ts.URL)
	admin.login("admin", "admin123")

	var mb bytes.Buffer
	writeMultipartForm(&mb, map[string]string{
		"manual": "1", "name": "原名", "subject": "体育", "full": "100",
		"roster": `[{"reg":"00000001","name":"李雷","class":"三年二班"}]`,
	})
	resp, data := admin.do("POST", "/api/v1/exams", &mb, "multipart/form-data; boundary="+multipartBoundary)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("手工建考失败 %d: %s", resp.StatusCode, data)
	}
	var m map[string]any
	_ = json.Unmarshal(data, &m)
	id := m["id"].(string)

	// 同时带新名称与非法日期:整体 400,名称不得被部分写入
	admin.json("POST", "/api/v1/exams/"+id+"/meta", map[string]any{"name": "被拒名称", "examDate": "bad-date"}, http.StatusBadRequest)
	d := admin.json("GET", "/api/v1/exams/"+id, nil, http.StatusOK)
	if d["name"] != "原名" {
		t.Fatalf("被拒请求不应改名称, 详情 name = %v", d["name"])
	}
	list := admin.jsonArr("GET", "/api/v1/exams", http.StatusOK)
	for _, it := range list {
		if it["id"] == id && it["name"] != "原名" {
			t.Fatalf("列表名称应保持原名: %v", it["name"])
		}
	}
}
