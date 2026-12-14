package bind

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

type EmbPage struct {
	Page int `form:"page"`
	Size int `form:"size"`
}

type EmbAuth struct {
	Tenant string `header:"x-tenant-id"`
	Token  string `cookie:"sid"`
}

type EmbDeep struct {
	EmbPage
	Sort string `form:"sort"`
}

type EmbLeaf struct {
	Count *int                  `form:"count"`
	File  *multipart.FileHeader `form:"file"`
}

type EmbMid struct {
	*EmbLeaf
	Tag string `form:"tag"`
}

type embUnexportedVal struct {
	Limit int `form:"limit"`
	inner int `form:"inner"` // 未导出字段应跳过
}

type embUnexportedPtr struct {
	Secret string `header:"X-Secret"`
}

type embUnexportedPtrBodyOnly struct {
	Payload string `json:"payload"`
}

func multipartFileReq(t *testing.T, target, fieldName, fileName, content string) *http.Request {
	t.Helper()

	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	fw, err := w.CreateFormFile(fieldName, fileName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, target, &b)
	req.Header.Set("Content-Type", w.FormDataContentType())
	return req
}

func TestEmbeddedValueSingleMultiAndMixed(t *testing.T) {
	type upload struct {
		Avatar *multipart.FileHeader `form:"avatar"`
	}
	type in struct {
		EmbDeep
		EmbAuth
		embUnexportedVal
		upload
		ID string `path:"id"`
	}

	req := multipartFileReq(t, "/users/42?page=3&size=20&sort=asc&limit=99&inner=7", "avatar", "a.png", "pngdata")
	req.SetPathValue("id", "42")
	req.Header.Set("X-Tenant-Id", "acme")
	req.Header.Set("Cookie", "sid=tok-1")

	var got in
	if err := Decode(req, &got, nil, nil); err != nil {
		t.Fatal(err)
	}

	if got.ID != "42" || got.Page != 3 || got.Size != 20 || got.Sort != "asc" || got.Limit != 99 {
		t.Fatalf("got = %+v, unexpected fields", got)
	}
	if got.inner != 0 {
		t.Fatalf("unexported inner = %d, want 0", got.inner)
	}
	if got.Tenant != "acme" || got.Token != "tok-1" {
		t.Fatalf("auth = %+v, want acme/tok-1", got.EmbAuth)
	}
	if got.Avatar == nil || got.Avatar.Filename != "a.png" {
		t.Fatalf("Avatar = %+v, want a.png", got.Avatar)
	}
}

func TestEmbeddedPointerLazyAlloc(t *testing.T) {
	type in struct {
		*EmbPage
		*EmbMid
		ID string `path:"id"`
	}

	t.Run("miss keeps embedded pointers nil", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/items/7", nil)
		req.SetPathValue("id", "7")

		var got in
		if err := Decode(req, &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.ID != "7" {
			t.Fatalf("ID = %q, want 7", got.ID)
		}
		if got.EmbPage != nil || got.EmbMid != nil {
			t.Fatalf("expected nil embedded pointers, got EmbPage=%+v EmbMid=%+v", got.EmbPage, got.EmbMid)
		}
	})

	t.Run("hit allocates multi-level embedded pointers and pointer leaf", func(t *testing.T) {
		req := multipartFileReq(t, "/items/8?page=2&count=5", "file", "doc.txt", "hello")
		req.SetPathValue("id", "8")

		var got in
		if err := Decode(req, &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.EmbPage == nil || got.Page != 2 {
			t.Fatalf("EmbPage = %+v, want Page=2", got.EmbPage)
		}
		if got.EmbMid == nil || got.EmbLeaf == nil || got.Count == nil || *got.Count != 5 {
			t.Fatalf("EmbMid/EmbLeaf = %+v, want Count=5", got.EmbMid)
		}
		if got.File == nil || got.File.Filename != "doc.txt" {
			t.Fatalf("File = %+v, want doc.txt", got.File)
		}
	})

	t.Run("pre-allocated pointer preserved on miss and overridden on hit", func(t *testing.T) {
		got := in{EmbPage: &EmbPage{Page: 10, Size: 50}}
		req := httptest.NewRequest(http.MethodGet, "/items/9?page=20", nil)
		req.SetPathValue("id", "9")

		if err := Decode(req, &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.EmbPage == nil || got.Page != 20 || got.Size != 50 {
			t.Fatalf("EmbPage = %+v, want Page=20 Size=50", got.EmbPage)
		}
	})
}

func TestEmbeddedShadowing(t *testing.T) {
	t.Run("outer tagged field shadows embedded", func(t *testing.T) {
		type in struct {
			EmbPage
			Page int `form:"p"`
		}
		req := httptest.NewRequest(http.MethodGet, "/?page=1&p=9&size=30", nil)
		var got in
		if err := Decode(req, &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.Page != 9 || got.EmbPage.Page != 0 || got.Size != 30 {
			t.Fatalf("got = %+v, want outer Page=9 inner Page=0 Size=30", got)
		}
	})

	t.Run("outer untagged field shadows embedded tagged field", func(t *testing.T) {
		type in struct {
			EmbPage
			Page int // 无位置 tag，仍应遮蔽内层 Page
		}
		req := httptest.NewRequest(http.MethodGet, "/?page=5&size=15", nil)
		var got in
		if err := Decode(req, &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.Page != 0 || got.EmbPage.Page != 0 || got.Size != 15 {
			t.Fatalf("got = %+v, want both Page=0 Size=15", got)
		}
	})

	t.Run("outer field before embedded shadows inner via seen backfill", func(t *testing.T) {
		type in struct {
			Page int `form:"p"` // 位于匿名嵌入之前（i > 0），触发末尾节点补录 [0:i)
			EmbPage
		}
		req := httptest.NewRequest(http.MethodGet, "/?page=1&p=9&size=30", nil)
		var got in
		if err := Decode(req, &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.Page != 9 || got.EmbPage.Page != 0 || got.Size != 30 {
			t.Fatalf("got = %+v, want outer Page=9 inner Page=0 Size=30", got)
		}
	})

	t.Run("outer field shadows unexported pointer embedded field", func(t *testing.T) {
		type in struct {
			*embUnexportedPtr
			Secret string `header:"X-Outer-Secret"`
		}
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-Outer-Secret", "ok")
		var got in
		if err := Decode(req, &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.Secret != "ok" || got.embUnexportedPtr != nil {
			t.Fatalf("got = %+v, want Secret=ok and nil embedded ptr", got)
		}
	})
}

func TestEmbeddedConflictsAndValidation(t *testing.T) {
	t.Run("same depth collision with tag", func(t *testing.T) {
		type a struct {
			ID string `form:"a_id"`
		}
		type b struct {
			ID string `form:"b_id"`
		}
		type in struct {
			a
			b
		}
		_, err := PlanFor(reflect.TypeFor[in]())
		if err == nil || !strings.Contains(err.Error(), "ambiguous embedded field") {
			t.Fatalf("err = %v, want ambiguous embedded field", err)
		}
	})

	t.Run("diamond embedding collision", func(t *testing.T) {
		type common struct {
			Page int `form:"page"`
		}
		type left struct{ common }
		type right struct{ common }
		type in struct {
			left
			right
		}
		_, err := PlanFor(reflect.TypeFor[in]())
		if err == nil || !strings.Contains(err.Error(), "ambiguous embedded field") {
			t.Fatalf("err = %v, want ambiguous embedded field", err)
		}
	})

	t.Run("multi-layer diamond collision reports ambiguous embedded field", func(t *testing.T) {
		type d0 struct {
			Page int `form:"page"`
		}
		type d1a struct{ d0 }
		type d1b struct{ d0 }
		type d2a struct {
			d1a
			d1b
		}
		type d2b struct {
			d1a
			d1b
		}
		type d3a struct {
			d2a
			d2b
		}
		type d3b struct {
			d2a
			d2b
		}
		type d4a struct {
			d3a
			d3b
		}
		type d4b struct {
			d3a
			d3b
		}
		type d5a struct {
			d4a
			d4b
		}
		type d5b struct {
			d4a
			d4b
		}
		type d6a struct {
			d5a
			d5b
		}
		type d6b struct {
			d5a
			d5b
		}
		type d7a struct {
			d6a
			d6b
		}
		type d7b struct {
			d6a
			d6b
		}
		type d8a struct {
			d7a
			d7b
		}
		type d8b struct {
			d7a
			d7b
		}
		type d9a struct {
			d8a
			d8b
		}
		type d9b struct {
			d8a
			d8b
		}
		type d10a struct {
			d9a
			d9b
		}
		type d10b struct {
			d9a
			d9b
		}
		type d11a struct {
			d10a
			d10b
		}
		type d11b struct {
			d10a
			d10b
		}
		type d12a struct {
			d11a
			d11b
		}
		type d12b struct {
			d11a
			d11b
		}
		type d13a struct {
			d12a
			d12b
		}
		type d13b struct {
			d12a
			d12b
		}
		type d14a struct {
			d13a
			d13b
		}
		type d14b struct {
			d13a
			d13b
		}
		type d15a struct {
			d14a
			d14b
		}
		type d15b struct {
			d14a
			d14b
		}
		type in struct {
			d15a
			d15b
		}
		_, err := PlanFor(reflect.TypeFor[in]())
		if err == nil || !strings.Contains(err.Error(), "ambiguous embedded field") {
			t.Fatalf("err = %v, want ambiguous embedded field", err)
		}
	})

	t.Run("same depth collision without positional tags allowed", func(t *testing.T) {
		type a struct {
			Note string
		}
		type b struct {
			Note string
		}
		type in struct {
			a
			b
			Page int `form:"page"`
		}
		p, err := PlanFor(reflect.TypeFor[in]())
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if !p.HasSources() {
			t.Fatal("expected HasSources() == true")
		}
	})

	t.Run("unexported pointer with positional tag fails", func(t *testing.T) {
		type in struct {
			*embUnexportedPtr
		}
		_, err := PlanFor(reflect.TypeFor[in]())
		if err == nil || !strings.Contains(err.Error(), "unexported embedded pointer struct cannot bind") {
			t.Fatalf("err = %v, want unexported embedded pointer struct cannot bind", err)
		}
	})

	t.Run("unexported pointer without positional tag allowed", func(t *testing.T) {
		type in struct {
			*embUnexportedPtrBodyOnly
			Page int `form:"page"`
		}
		p, err := PlanFor(reflect.TypeFor[in]())
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if !p.HasSources() {
			t.Fatal("expected HasSources() == true")
		}
	})

	t.Run("unexported anonymous struct with positional tag is not expanded", func(t *testing.T) {
		type in struct {
			embUnexportedVal `form:"u"`
		}
		p, err := PlanFor(reflect.TypeFor[in]())
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if p.HasSources() {
			t.Fatal("expected HasSources() == false for tagged unexported anonymous struct")
		}
	})

	t.Run("shadowed anonymous struct with positional tag is not expanded", func(t *testing.T) {
		type inner struct {
			EmbPage `form:"ep"`
		}
		type in struct {
			EmbPage string // 遮蔽内层带 tag 的匿名结构体 EmbPage
			inner
		}
		p, err := PlanFor(reflect.TypeFor[in]())
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if p.HasSources() {
			t.Fatal("expected HasSources() == false for shadowed tagged anonymous struct")
		}
	})

	t.Run("anonymous struct with positional tag non-TextUnmarshaler fails", func(t *testing.T) {
		type in struct {
			EmbPage `form:"pq"`
		}
		_, err := PlanFor(reflect.TypeFor[in]())
		if err == nil || !strings.Contains(err.Error(), "unsupported binding type") {
			t.Fatalf("err = %v, want unsupported binding type", err)
		}
	})

	t.Run("anonymous time.Time with positional tag binds as TextUnmarshaler", func(t *testing.T) {
		type in struct {
			time.Time `form:"at"`
		}
		req := httptest.NewRequest(http.MethodGet, "/?at=2026-12-08T10:00:00Z", nil)
		var got in
		if err := Decode(req, &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		want := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
		if !got.Time.Equal(want) {
			t.Fatalf("Time = %v, want %v", got.Time, want)
		}
	})

	t.Run("anonymous struct embedding TextUnmarshaler binds via UnmarshalText", func(t *testing.T) {
		type in struct {
			T struct{ time.Time } `form:"at"`
		}
		req := httptest.NewRequest(http.MethodGet, "/?at=2026-12-08T10:00:00Z", nil)
		var got in
		if err := Decode(req, &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		want := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
		if !got.T.Time.Equal(want) {
			t.Fatalf("T.Time = %v, want %v", got.T.Time, want)
		}
	})
}

type SelfCycleNode struct {
	*SelfCycleNode
	Name string `form:"name"`
}

type MutualCycleA struct {
	*MutualCycleB
	A string `form:"a"`
}

type MutualCycleB struct {
	*MutualCycleA
	B string `form:"b"`
}

func TestEmbeddedPointerCyclesDoNotLoop(t *testing.T) {
	t.Run("self cycle", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/?name=root", nil)
		var got SelfCycleNode
		if err := Decode(req, &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.Name != "root" || got.SelfCycleNode != nil {
			t.Fatalf("got = %+v, want Name=root and nil SelfCycleNode", got)
		}
	})

	t.Run("mutual cycle", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/?a=1&b=2", nil)
		var got MutualCycleA
		if err := Decode(req, &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.A != "1" || got.MutualCycleB == nil || got.B != "2" || got.MutualCycleB.MutualCycleA != nil {
			t.Fatalf("got = %+v, want A=1 B=2 and nil back-edge", got)
		}
	})
}

type EmbNamedShadow struct {
	Size int `form:"size"`
}

func TestEmbeddedAnonymousFieldShadowingAndConflict(t *testing.T) {
	t.Run("untagged anonymous struct shadows deeper tagged field of same name", func(t *testing.T) {
		type inner struct {
			EmbNamedShadow int `form:"shadow"`
		}
		type in struct {
			EmbNamedShadow
			inner
		}

		req := httptest.NewRequest(http.MethodGet, "/?size=12&shadow=99", nil)
		var got in
		if err := Decode(req, &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.Size != 12 || got.inner.EmbNamedShadow != 0 {
			t.Fatalf("got = %+v, want Size=12 and inner.EmbNamedShadow=0", got)
		}
	})

	t.Run("same depth anonymous struct conflicts with tagged field (anon first)", func(t *testing.T) {
		type a struct{ EmbNamedShadow }
		type b struct {
			EmbNamedShadow string `form:"x"`
		}
		type in struct {
			a
			b
		}
		_, err := PlanFor(reflect.TypeFor[in]())
		if err == nil || !strings.Contains(err.Error(), "ambiguous embedded field") {
			t.Fatalf("err = %v, want ambiguous embedded field", err)
		}
	})

	t.Run("same depth anonymous struct conflicts with tagged field (tagged first)", func(t *testing.T) {
		type a struct {
			EmbNamedShadow string `form:"x"`
		}
		type b struct{ EmbNamedShadow }
		type in struct {
			a
			b
		}
		_, err := PlanFor(reflect.TypeFor[in]())
		if err == nil || !strings.Contains(err.Error(), "ambiguous embedded field") {
			t.Fatalf("err = %v, want ambiguous embedded field", err)
		}
	})
}

func TestEmbeddedFieldParseError(t *testing.T) {
	type in struct {
		*EmbPage
	}

	req := httptest.NewRequest(http.MethodGet, "/?page=abc", nil)
	var got in
	err := Decode(req, &got, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "bind: form.Page:") {
		t.Fatalf("err = %v, want bind: form.Page:", err)
	}
}

func TestPlanNilHasSources(t *testing.T) {
	var p *Plan
	if p.HasSources() {
		t.Fatal("expected (*Plan)(nil).HasSources() == false")
	}
}

func TestPlanNonStructAndNonStructEmbedded(t *testing.T) {
	p, err := PlanFor(reflect.TypeFor[[]string]())
	if err != nil {
		t.Fatalf("PlanFor([]string) err = %v, want nil", err)
	}
	if p.HasSources() {
		t.Fatal("expected HasSources() == false for non-struct IN")
	}

	type in struct {
		io.Reader
		ID int `form:"id"`
	}
	req := httptest.NewRequest(http.MethodGet, "/?id=42", nil)
	var got in
	if err := Decode(req, &got, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got.ID != 42 {
		t.Fatalf("ID = %d, want 42", got.ID)
	}
}

func TestPlanDeepSiblingEmbeddedIndexIsolation(t *testing.T) {
	type leafA struct {
		A string `form:"a"`
	}
	type leafB struct {
		B string `form:"b"`
	}
	type lvl3 struct {
		leafA
		leafB
	}
	type lvl2 struct{ lvl3 }
	type lvl1 struct{ lvl2 }
	type in struct{ lvl1 }

	req := httptest.NewRequest(http.MethodGet, "/?a=alpha&b=beta", nil)
	var got in
	if err := Decode(req, &got, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got.A != "alpha" || got.B != "beta" {
		t.Fatalf("got = (A=%q, B=%q), want (alpha, beta)", got.A, got.B)
	}

	p, err := PlanFor(reflect.TypeFor[in]())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range p.fields[0] {
		if cap(f.index) != len(f.index) {
			t.Fatalf("field %s index cap = %d, want len %d (clipped)", f.name, cap(f.index), len(f.index))
		}
	}
}

func TestPlanFileFieldIgnoresNonFormTags(t *testing.T) {
	t.Run("single file with header tag only", func(t *testing.T) {
		type in struct {
			Avatar *multipart.FileHeader `header:"X-Avatar"`
		}
		p, err := PlanFor(reflect.TypeFor[in]())
		if err != nil {
			t.Fatalf("PlanFor err = %v, want nil", err)
		}
		if p.HasSources() {
			t.Fatal("expected HasSources() == false when file field has no form tag")
		}
	})

	t.Run("single file with form and cookie tags binds form only", func(t *testing.T) {
		type in struct {
			Avatar *multipart.FileHeader `form:"avatar" cookie:"c"`
		}
		p, err := PlanFor(reflect.TypeFor[in]())
		if err != nil {
			t.Fatalf("PlanFor err = %v, want nil", err)
		}
		if len(p.files) != 1 || len(p.fields[1]) != 0 {
			t.Fatalf("files=%d cookie=%d, want 1 and 0", len(p.files), len(p.fields[1]))
		}
	})

	t.Run("file slice with path tag only", func(t *testing.T) {
		type in struct {
			Files []*multipart.FileHeader `path:"files"`
		}
		p, err := PlanFor(reflect.TypeFor[in]())
		if err != nil {
			t.Fatalf("PlanFor err = %v, want nil", err)
		}
		if p.HasSources() {
			t.Fatal("expected HasSources() == false when file slice has no form tag")
		}
	})
}

// TestScanDiamondPruningBounded 锁定 scan 的同层 2-copy 剪枝上限：无位置 tag 的连续菱形
// 若退化为逐层全量入队，节点数按 2^depth 膨胀，单次扫描分配数会从两位数跳到数千。
// 用 reflect.StructOf 现场搭出 conflict-free 菱形，免去手写 2^depth 个嵌入类型。
// 直接调 scan（而非 PlanFor）以绕开进程级缓存，才能用 AllocsPerRun 观察单次扫描成本。
func TestScanDiamondPruningBounded(t *testing.T) {
	const depth = 12
	leafA := reflect.StructOf([]reflect.StructField{{Name: "X", Type: reflect.TypeFor[int]()}})
	leafB := reflect.StructOf([]reflect.StructField{{Name: "Y", Type: reflect.TypeFor[int]()}})
	mk := func(t1, t2 reflect.Type) reflect.Type {
		return reflect.StructOf([]reflect.StructField{
			{Name: "A", Type: t1, Anonymous: true},
			{Name: "B", Type: t2, Anonymous: true},
		})
	}
	prevA, prevB := leafA, leafB
	for range depth {
		prevA, prevB = mk(prevA, prevB), mk(prevB, prevA)
	}
	top := mk(prevA, prevB)

	if p := scan(top); p.err != nil || p.HasSources() {
		t.Fatalf("scan err = %v, sources = %v; want a conflict-free plan without sources", p.err, p.HasSources())
	}
	// 剪枝生效时每个类型每层最多入队 2 次，分配数为两位数；剪枝缺失时按 2^depth 膨胀。
	// 阈值只拦指数膨胀，不约束固定的常数分配。
	if allocs := testing.AllocsPerRun(3, func() { _ = scan(top) }); allocs > 200 {
		t.Fatalf("scan allocated %.0f times for a %d-level conflict-free diamond, want <= 200 (2-copy pruning may be missing)", allocs, depth)
	}
}

// TestPlanScanLayerSeenBounds 锁定 scan 在原地分区查重（seen[base:tagAt] / seen[tagAt:limit]）上的 3 个边界：
// 1. seen[tagAt:limit]：base > 0 时非末节点无 tag 字段撞上同层带 tag 兄弟仍报歧义；
// 2. seen[:base]：末节点无 tag 字段被浅层同名字段遮蔽时不误报；
// 3. seen[base:tagAt]：末节点无 tag 字段撞上同层无 tag 兄弟时不误报。
func TestPlanScanLayerSeenBounds(t *testing.T) {
	t.Run("non-last untagged sibling conflicts with tagged sibling when base > 0", func(t *testing.T) {
		type a struct {
			Page int `form:"page"`
		}
		type b struct {
			Page int
		}
		type c struct {
			Other int
		}
		type in struct {
			Outer int
			a
			b
			c
		}
		_, err := PlanFor(reflect.TypeFor[in]())
		if err == nil || !strings.Contains(err.Error(), "ambiguous embedded field") {
			t.Fatalf("PlanFor err = %v, want ambiguous embedded field", err)
		}
	})

	t.Run("last untagged sibling shadowed by outer field does not conflict when layer is tagged", func(t *testing.T) {
		type a struct {
			Y int `form:"y"`
		}
		type b struct {
			X int
		}
		type in struct {
			X int `form:"x"`
			a
			b
		}
		p, err := PlanFor(reflect.TypeFor[in]())
		if err != nil {
			t.Fatalf("PlanFor err = %v, want nil", err)
		}
		if len(p.fields[0]) != 2 {
			t.Fatalf("len(fields[0]) = %d, want 2 (outer X and a.Y)", len(p.fields[0]))
		}
	})

	t.Run("last untagged sibling sharing untagged name with tagged sibling does not conflict", func(t *testing.T) {
		type a struct {
			Plain int
			Y     int `form:"y"`
		}
		type b struct {
			Plain int
		}
		type in struct {
			a
			b
		}
		p, err := PlanFor(reflect.TypeFor[in]())
		if err != nil {
			t.Fatalf("PlanFor err = %v, want nil", err)
		}
		if len(p.fields[0]) != 1 {
			t.Fatalf("len(fields[0]) = %d, want 1 (a.Y only)", len(p.fields[0]))
		}
	})
}
