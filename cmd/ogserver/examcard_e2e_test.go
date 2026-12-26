package main

// 考试详情「下载答题卡」与「个体成绩查阅」回归:
//   - 建考后 GET /api/v1/exams/{id}/card 用考试保存的版式出空白答题卡:
//     A4 SVG(210mm)、A3 两拼母版(420mm 横放 + 中缝裁切线)、PNG;越界参数 400;
//   - 详情 JSON 带 cardPages(下载入口按页数决定 A4 分页/A3 两拼)与 scores
//     (个体成绩一览:卷号/考号/姓名/缺考标记,供详情页搜索查个体成绩)。

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExamCardDownloadAndScoresE2E(t *testing.T) {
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

	fx := buildFixture(t)
	roster := `[{"reg":"00000001","name":"李雷","class":"三年二班"},{"reg":"00000002","name":"韩梅梅","class":"三年二班"}]`
	var b bytes.Buffer
	lb, _ := json.Marshal(fx.layout)
	kb, _ := json.Marshal(fx.key)
	writeMultipartForm(&b, map[string]string{
		"name": "答题卡下载测试", "subject": "数学",
		"layout": string(lb), "key": string(kb), "roster": roster,
	})
	resp, data := teacher.do("POST", "/api/v1/exams", &b, "multipart/form-data; boundary="+multipartBoundary)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("建考失败 %d: %s", resp.StatusCode, data)
	}
	var created map[string]any
	_ = json.Unmarshal(data, &created)
	id := created["id"].(string)

	// —— 答题卡下载:A4 SVG ——
	resp, svg := teacher.do("GET", "/api/v1/exams/"+id+"/card", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("下载 A4 答题卡失败 %d: %s", resp.StatusCode, svg)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "image/svg+xml") {
		t.Fatalf("A4 Content-Type = %q", ct)
	}
	if !strings.Contains(string(svg), `width="210mm"`) || !strings.Contains(string(svg), "<text") {
		t.Fatalf("A4 SVG 尺寸/内容异常(应 210mm 且带题号文字)")
	}
	if resp.Header.Get("X-Pages") != "1" {
		t.Fatalf("X-Pages = %q,期望 1", resp.Header.Get("X-Pages"))
	}

	// —— A3 原生两拼母版:420mm 横放 + 裁切线 ——
	resp, svgA3 := teacher.do("GET", "/api/v1/exams/"+id+"/card?impose=2", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("下载 A3 两拼失败 %d: %s", resp.StatusCode, svgA3)
	}
	if !strings.Contains(string(svgA3), `width="420mm"`) || !strings.Contains(string(svgA3), "stroke-dasharray") {
		t.Fatalf("A3 两拼母版应 420mm 且含中缝虚线裁切线")
	}

	// —— PNG 位图 ——
	resp, pngData := teacher.do("GET", "/api/v1/exams/"+id+"/card?format=png", nil, "")
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/png" || len(pngData) < 500 {
		t.Fatalf("PNG 出卡异常 status=%d ct=%q size=%d", resp.StatusCode, resp.Header.Get("Content-Type"), len(pngData))
	}

	// —— 非法参数 ——
	if r, _ := teacher.do("GET", "/api/v1/exams/"+id+"/card?page=9", nil, ""); r.StatusCode != http.StatusBadRequest {
		t.Fatalf("page 越界应 400,得到 %d", r.StatusCode)
	}
	if r, _ := teacher.do("GET", "/api/v1/exams/"+id+"/card?impose=3", nil, ""); r.StatusCode != http.StatusBadRequest {
		t.Fatalf("impose 非法应 400,得到 %d", r.StatusCode)
	}

	// —— 详情:cardPages=1 + scores 个体成绩一览(补录一名缺考后可见) ——
	d := teacher.json("GET", "/api/v1/exams/"+id, nil, http.StatusOK)
	if d["cardPages"] != float64(1) {
		t.Fatalf("cardPages = %v,期望 1", d["cardPages"])
	}
	admin.json("POST", "/api/v1/exams/"+id+"/manual", map[string]any{"reg": "00000001", "absent": true}, http.StatusOK)
	d = teacher.json("GET", "/api/v1/exams/"+id, nil, http.StatusOK)
	scores, _ := d["scores"].([]any)
	if len(scores) != 1 {
		t.Fatalf("scores 应有 1 行(补录 1 人),得到 %d: %v", len(scores), d["scores"])
	}
	row, _ := scores[0].(map[string]any)
	if row["reg"] != "00000001" || row["name"] != "李雷" || row["absent"] != true || row["student"] != float64(1) {
		t.Fatalf("scores 行内容不符: %v", row)
	}
}
