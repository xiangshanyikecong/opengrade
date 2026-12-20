package main

// 自定义班级分类回归:建考选班级时按自定义口径快速勾选。
//   - 初始 GET /api/v1/school 带 classGroups=[](空数组非 null);
//   - 仅管理员可 PUT /api/v1/school/class-groups;教师 403;
//   - 分类名去空白、拒绝空名/重名;分类内班级去空白去重;允许一个班属于多个分类;
//   - 落盘 school.json,重新加载仍在。

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSchoolClassGroupsE2E(t *testing.T) {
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

	sch := teacher.json("GET", "/api/v1/school", nil, http.StatusOK)
	if arr, ok := sch["classGroups"].([]any); !ok || len(arr) != 0 {
		t.Fatalf("初始 classGroups 应为空数组:%v", sch["classGroups"])
	}

	// 教师无权写入
	if code := teacher.code("PUT", "/api/v1/school/class-groups", jsonBody(map[string]any{"classGroups": []any{}}), "application/json"); code != http.StatusForbidden {
		t.Fatalf("教师改自定义分类应 403,得到 %d", code)
	}

	// 空名校验
	admin.json("PUT", "/api/v1/school/class-groups", map[string]any{"classGroups": []map[string]any{{"name": "  ", "classes": []string{"三年二班"}}}}, http.StatusBadRequest)
	// 重名校验
	admin.json("PUT", "/api/v1/school/class-groups", map[string]any{"classGroups": []map[string]any{
		{"name": "物理班", "classes": []string{"三年二班"}},
		{"name": "物理班", "classes": []string{"三年一班"}},
	}}, http.StatusBadRequest)

	// 正常保存:名称/班级去空白,组内重复班级去重;一个班可同时属于多个分类
	admin.json("PUT", "/api/v1/school/class-groups", map[string]any{"classGroups": []map[string]any{
		{"name": " 物理班 ", "classes": []string{"三年二班", " 三年一班 ", "三年二班", ""}},
		{"name": "文科班", "classes": []string{"三年二班"}},
	}}, http.StatusOK)

	sch = teacher.json("GET", "/api/v1/school", nil, http.StatusOK)
	arr, _ := sch["classGroups"].([]any)
	if len(arr) != 2 {
		t.Fatalf("应有 2 个自定义分类:%v", sch["classGroups"])
	}
	g0 := arr[0].(map[string]any)
	cls0 := g0["classes"].([]any)
	if g0["name"] != "物理班" || len(cls0) != 2 || cls0[0] != "三年二班" || cls0[1] != "三年一班" {
		t.Fatalf("第一组规范化错误:%v", g0)
	}
	g1 := arr[1].(map[string]any)
	if g1["name"] != "文科班" || len(g1["classes"].([]any)) != 1 {
		t.Fatalf("第二组错误(允许交叠):%v", g1)
	}

	// 落盘:重新从数据目录加载仍在
	reloaded, err := LoadSchool(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.ClassGroupsSnapshot(); len(got) != 2 || got[1].Name != "文科班" {
		t.Fatalf("重载后分类丢失:%+v", got)
	}
}
