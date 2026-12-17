package bind

import (
	"fmt"
	"io"
	"math/rand/v2"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// TestScanMatchesNaiveOracle 用朴素 map 实现作对照预言机，批量随机生成多层匿名嵌入结构体
// （覆盖值/指针嵌入、多兄弟同层撞名、浅层遮蔽、菱形嵌入、多来源 tag 与尾节点补录），
// 锁定 scan 的 seen 四分区原地交换、同层 2-copy 剪枝与 index 切片隔离（cap == len）不变式。
func TestScanMatchesNaiveOracle(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261214, 7))
	names := []string{"A", "B", "C", "D", "E", "F", "G", "H"}
	tags := []reflect.StructTag{
		"",
		"",
		"",
		`form:"f"`,
		`cookie:"c"`,
		`header:"X-H"`,
		`path:"p"`,
		`form:"f" header:"X-H"`,
	}

	var genStruct func(depth, id int, pool []reflect.Type) reflect.Type
	genStruct = func(depth, id int, pool []reflect.Type) reflect.Type {
		nf := 1 + rng.IntN(5)
		used := make(map[string]bool, nf)
		fields := make([]reflect.StructField, 0, nf)
		for k := range nf {
			// 35% 概率插入匿名嵌入结构体（含指针嵌入与复用已有子类型制造菱形）。
			if depth > 0 && rng.IntN(100) < 35 {
				var sub reflect.Type
				if len(pool) > 0 && rng.IntN(2) == 0 {
					sub = pool[rng.IntN(len(pool))]
				} else {
					sub = genStruct(depth-1, id*10+k+1, pool)
					pool = append(pool, sub)
				}
				embName := fmt.Sprintf("Emb%d_%d_%d", depth, id, k)
				if used[embName] {
					continue
				}
				used[embName] = true
				ft := sub
				if rng.IntN(3) == 0 {
					ft = reflect.PointerTo(sub)
				}
				fields = append(fields, reflect.StructField{
					Name:      embName,
					Type:      ft,
					Anonymous: true,
				})
				continue
			}

			name := names[rng.IntN(len(names))]
			if used[name] {
				continue
			}
			used[name] = true
			fields = append(fields, reflect.StructField{
				Name: name,
				Type: reflect.TypeFor[string](),
				Tag:  tags[rng.IntN(len(tags))],
			})
		}
		if len(fields) == 0 {
			fields = append(fields, reflect.StructField{Name: "Fallback", Type: reflect.TypeFor[int]()})
		}
		return reflect.StructOf(fields)
	}

	type oracleRec struct {
		bucket int
		name   string
		key    string
		path   []int
	}

	// naiveScan 用朴素每层独立 map + 显式切片拷贝实现与 scan 相同的 Go 提升与遮蔽语义，作为黑盒对照基准。
	naiveScan := func(root reflect.Type) (recs []oracleRec, ambiguous bool) {
		type node struct {
			typ   reflect.Type
			index []int
		}
		outer := make(map[string]bool)
		visited := make(map[reflect.Type]bool)
		cur := []node{{typ: root}}

		for len(cur) > 0 {
			for _, n := range cur {
				visited[n.typ] = true
			}
			curTag := make(map[string]bool)
			curUntag := make(map[string]bool)
			var next []node
			nextCount := make(map[reflect.Type]int)

			for _, n := range cur {
				// 同一节点内字段名互异，先收集再并入本层 map，模拟跨兄弟查重。
				nodeTag := make(map[string]bool)
				nodeUntag := make(map[string]bool)

				for i := range n.typ.NumField() {
					sf := n.typ.Field(i)
					if !sf.IsExported() && !sf.Anonymous {
						continue
					}
					keys := [4]string{
						sf.Tag.Get(tagForm),
						sf.Tag.Get(tagCookie),
						sf.Tag.Get(tagHeader),
						sf.Tag.Get(tagPath),
					}
					hasTag := keys != [4]string{}
					bind := false

					if sf.IsExported() {
						if hasTag {
							if outer[sf.Name] {
								// 被更浅层遮蔽，静默跳过。
							} else if curTag[sf.Name] || curUntag[sf.Name] {
								return nil, true
							} else {
								bind = true
								nodeTag[sf.Name] = true
							}
						} else {
							if curTag[sf.Name] {
								return nil, true
							}
							if !outer[sf.Name] {
								nodeUntag[sf.Name] = true
							}
						}
					}

					if bind {
						path := append(slices.Clone(n.index), i)
						for b, k := range keys {
							if k != "" {
								recs = append(recs, oracleRec{bucket: b, name: sf.Name, key: k, path: path})
							}
						}
						continue
					}

					if !sf.Anonymous || hasTag {
						continue
					}
					ft := sf.Type
					if ft.Kind() == reflect.Pointer {
						ft = ft.Elem()
					}
					if ft.Kind() != reflect.Struct || visited[ft] || nextCount[ft] >= 2 {
						continue
					}
					nextCount[ft]++
					next = append(next, node{typ: ft, index: append(slices.Clone(n.index), i)})
				}

				for k := range nodeTag {
					curTag[k] = true
				}
				for k := range nodeUntag {
					curUntag[k] = true
				}
			}

			for k := range curTag {
				outer[k] = true
			}
			for k := range curUntag {
				outer[k] = true
			}
			cur = next
		}
		return recs, false
	}

	const cases = 200
	var ambCount, okCount int
	for c := range cases {
		typ := genStruct(3, c+1, nil)
		got := scan(typ)
		wantRecs, wantAmb := naiveScan(typ)

		if (got.err != nil) != wantAmb {
			t.Fatalf("case %d: scan err = %v, oracle ambiguous = %v (type %v)", c, got.err, wantAmb, typ)
		}
		if wantAmb {
			ambCount++
			continue
		}
		okCount++

		var wantByBucket [4][]oracleRec
		for _, wr := range wantRecs {
			wantByBucket[wr.bucket] = append(wantByBucket[wr.bucket], wr)
		}
		for b := range got.fields {
			gotBucket, wantBucket := got.fields[b], wantByBucket[b]
			if len(gotBucket) != len(wantBucket) {
				t.Fatalf("case %d bucket %d: got %d bound fields, want %d\ngot:  %v\nwant: %v", c, b, len(gotBucket), len(wantBucket), gotBucket, wantBucket)
			}
			for i, f := range gotBucket {
				if cap(f.index) != len(f.index) {
					t.Fatalf("case %d: field %s index cap=%d != len=%d (aliasing risk)", c, f.name, cap(f.index), len(f.index))
				}
				gr := oracleRec{bucket: b, name: f.name, key: f.key, path: append([]int{int(f.index0)}, f.index...)}
				wr := wantBucket[i]
				if gr.name != wr.name || gr.key != wr.key || !slices.Equal(gr.path, wr.path) {
					t.Fatalf("case %d bucket %d field %d: got %+v, want %+v (order matters)", c, b, i, gr, wr)
				}
			}
		}
	}

	if ambCount == 0 || okCount == 0 {
		t.Fatalf("generator coverage too narrow: ok=%d ambiguous=%d", okCount, ambCount)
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

func TestPlanRejectsInvalidCookieName(t *testing.T) {
	withCookie := func(name string) reflect.Type {
		return reflect.StructOf([]reflect.StructField{{
			Name: "Value",
			Type: reflect.TypeFor[string](),
			Tag:  reflect.StructTag(`cookie:"` + name + `"`),
		}})
	}

	if validCookieName("") {
		t.Fatal(`validCookieName("") = true, want false`)
	}
	if _, err := PlanFor(withCookie("a!#$%&'*+-.^_`|~09AZaz")); err != nil {
		t.Fatalf("PlanFor(allowed token chars) = %v, want nil", err)
	}
	for _, name := range []string{"bad name", "bad;name", "bad=name", "会话", `bad\tname`} {
		if _, err := PlanFor(withCookie(name)); err == nil || !strings.HasPrefix(err.Error(), "bind: field ") || !strings.Contains(err.Error(), "invalid cookie name") {
			t.Errorf("PlanFor(cookie %q) = %v, want bind: field ... invalid cookie name", name, err)
		}
	}

	type in struct {
		SID string `cookie:"bad name" form:"sid"`
	}
	var dst in
	req := httptest.NewRequest(http.MethodGet, "/?sid=ok", nil)
	if err := Decode(req, &dst, nil, nil); err == nil || !strings.Contains(err.Error(), "invalid cookie name") {
		t.Fatalf("Decode invalid cookie tag = %v, want invalid cookie name", err)
	}
}

// buildDiamond 构造 depth 层交错菱形匿名嵌入结构体，用于验证剪枝界限与深层菱形冲突检测。
func buildDiamond(depth int, leafA, leafB reflect.Type) reflect.Type {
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
	return mk(prevA, prevB)
}

// TestScanDiamondPruningBounded 锁定 scan 的同层 2-copy 剪枝上限：无位置 tag 的连续菱形
// 若退化为逐层全量入队，节点数按 2^depth 膨胀，单次扫描分配数会从两位数跳到数千。
// 用 reflect.StructOf 现场搭出 conflict-free 菱形，免去手写 2^depth 个嵌入类型。
// 直接调 scan（而非 PlanFor）以绕开进程级缓存，才能用 AllocsPerRun 观察单次扫描成本。
func TestScanDiamondPruningBounded(t *testing.T) {
	const depth = 12
	leafA := reflect.StructOf([]reflect.StructField{{Name: "X", Type: reflect.TypeFor[int]()}})
	leafB := reflect.StructOf([]reflect.StructField{{Name: "Y", Type: reflect.TypeFor[int]()}})
	top := buildDiamond(depth, leafA, leafB)

	if p := scan(top); p.err != nil || p.HasSources() {
		t.Fatalf("scan err = %v, sources = %v; want a conflict-free plan without sources", p.err, p.HasSources())
	}
	// 剪枝生效时每个类型每层最多入队 2 次，分配数为两位数；剪枝缺失时按 2^depth 膨胀。
	// 阈值只拦指数膨胀，不约束固定的常数分配。
	if allocs := testing.AllocsPerRun(3, func() { _ = scan(top) }); allocs > 200 {
		t.Fatalf("scan allocated %.0f times for a %d-level conflict-free diamond, want <= 200 (2-copy pruning may be missing)", allocs, depth)
	}
}

// 同形无环对照：字段、深度与标签分别对齐 SelfCycleNode 与 MutualCycleA，只去掉回边；
// 两者需随上两个 fixture 同步，否则动态基线会漂移。
type (
	SelfCycleControl struct {
		Name string `form:"name"`
	}
	MutualCycleControlA struct {
		*MutualCycleControlB
		A string `form:"a"`
	}
	MutualCycleControlB struct {
		B string `form:"b"`
	}
)

// TestScanCycleQueueBounded 锁定 j < end 剪枝：自环/互环结构命中 q[:end] 已扫类型时必须直接跳过入队，
// 不得再入队第二份重扫下一层。上限取同形无环对照的分配数 + 2，让无关的常数级分配变化两边同步抵消；
// 去掉 j < end 后 self 由 2 升到 5（+3）、mutual 由 7 升到 12（+5），本测试即失败。
func TestScanCycleQueueBounded(t *testing.T) {
	cases := []struct {
		name     string
		typ      reflect.Type
		baseline reflect.Type
	}{
		{"self cycle", reflect.TypeFor[SelfCycleNode](), reflect.TypeFor[SelfCycleControl]()},
		{"mutual cycle", reflect.TypeFor[MutualCycleA](), reflect.TypeFor[MutualCycleControlA]()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if p := scan(tc.typ); p.err != nil {
				t.Fatalf("scan err = %v, want nil", p.err)
			}
			got := testing.AllocsPerRun(5, func() { _ = scan(tc.typ) })
			base := testing.AllocsPerRun(5, func() { _ = scan(tc.baseline) })
			if got > base+2 {
				t.Fatalf("scan allocated %.0f times, want <= %.0f (same-shape acyclic twin allocates %.0f; j < end pruning may be missing)", got, base+2, base)
			}
		})
	}
}

// TestPlanScanLayerSeenBounds 覆盖 scan 原地分区查重的 3 个可观测边界，外加 1 个只省 seen 容量的去重 guard：
// 1. seen[tagAt:limit]：base > 0 时非末节点无 tag 字段撞上同层带 tag 兄弟仍报歧义；
// 2. seen[:base]：末节点无 tag 字段与浅层同名字段同名时不误报（无 tag 分支只查本层）；
// 3. keep=false：末节点无 tag 字段与同层无 tag 兄弟同名时不误报（不查也不落账）；
// 4. seen[base:tagAt]：非末节点无 tag 字段与同层无 tag 兄弟同名时不误报；该去重删掉也不改变 Plan 输出。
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

	t.Run("last untagged sibling sharing untagged name does not conflict", func(t *testing.T) {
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

	t.Run("non-last untagged sibling sharing untagged name does not conflict", func(t *testing.T) {
		type a struct{ Plain int }
		type b struct{ Plain int }
		type c struct{ Other int }
		type in struct {
			a
			b
			c
		}
		// 只锁“不误报”：seen[base:tagAt] 去重只避免 seen 冗余，删掉也不改变 Plan 输出。
		p, err := PlanFor(reflect.TypeFor[in]())
		if err != nil {
			t.Fatalf("PlanFor err = %v, want nil", err)
		}
		if p.HasSources() {
			t.Fatal("expected HasSources() == false for untagged-only fields")
		}
	})
}

var benchPlanSink *Plan

type (
	benchFlat struct {
		ID                         int64  `path:"id"`
		Page                       int    `form:"page"`
		Size                       int    `form:"size"`
		Token                      string `header:"Authorization"`
		Sess                       string `cookie:"sid"`
		F1, F2, F3, F4, F5, F6, F7 string
	}
	benchEmbedLeaf struct {
		E1         int    `form:"e1"`
		E2         string `header:"X-E2"`
		U1, U2, U3 string
	}
	benchSingleEmbed struct {
		benchEmbedLeaf
		ID         int64 `path:"id"`
		A, B, C, D string
	}
	benchSib1 struct {
		S1     string `form:"s1"`
		X1, Y1 string
	}
	benchSib2 struct {
		S2     string `form:"s2"`
		X2, Y2 string
	}
	benchMultiSibling struct {
		benchSib1
		benchSib2
		Top int `path:"top"`
	}
	benchDeepLeaf struct {
		Leaf int `form:"leaf"`
	}
	benchDeepMid struct {
		M01, M02, M03, M04, M05, M06, M07, M08, M09, M10 string
		benchDeepLeaf
	}
	benchBigOuterBackfill struct {
		benchDeepMid
		O01, O02, O03, O04, O05, O06, O07, O08, O09, O10 string
		O11, O12, O13, O14, O15, O16, O17, O18, O19, O20 string
	}
)

// BenchmarkScan 锁定注册期 scan 在平铺、单嵌入、多兄弟与大外层深补录形态下的耗时与分配回归基线。
func BenchmarkScan(b *testing.B) {
	cases := []struct {
		name string
		typ  reflect.Type
	}{
		{"Flat", reflect.TypeFor[benchFlat]()},
		{"SingleEmbed", reflect.TypeFor[benchSingleEmbed]()},
		{"MultiSibling", reflect.TypeFor[benchMultiSibling]()},
		{"BigOuterBackfill", reflect.TypeFor[benchBigOuterBackfill]()},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				benchPlanSink = scan(tc.typ)
			}
		})
	}
}
