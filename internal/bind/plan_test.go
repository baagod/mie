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
		"", "", "",
		`form:"f"`, `cookie:"c"`, `header:"X-H"`, `path:"p"`, `form:"f" header:"X-H"`,
	}

	var genStruct func(depth, id int, pool []reflect.Type) reflect.Type
	genStruct = func(depth, id int, pool []reflect.Type) reflect.Type {
		nf := 1 + rng.IntN(5)
		used := make(map[string]bool, nf)
		fields := make([]reflect.StructField, 0, nf)
		for k := range nf {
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
				fields = append(fields, reflect.StructField{Name: embName, Type: ft, Anonymous: true})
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
		key    string
		path   []int
	}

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
								recs = append(recs, oracleRec{bucket: b, key: k, path: path})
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
					t.Fatalf("case %d: field %s index cap=%d != len=%d (aliasing risk)", c, f.key, cap(f.index), len(f.index))
				}
				gr := oracleRec{bucket: b, key: f.key, path: append([]int{int(f.index0)}, f.index...)}
				wr := wantBucket[i]
				if gr.key != wr.key || !slices.Equal(gr.path, wr.path) {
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
	assertPlanHasSources(t, reflect.TypeFor[[]string](), false)

	var got struct {
		io.Reader
		ID int `form:"id"`
	}
	if err := Decode(httptest.NewRequest(http.MethodGet, "/?id=42", nil), &got, nil, nil); err != nil || got.ID != 42 {
		t.Fatalf("got = %d/%v, want 42/nil", got.ID, err)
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

	var got in
	if err := Decode(httptest.NewRequest(http.MethodGet, "/?a=alpha&b=beta", nil), &got, nil, nil); err != nil {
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
			t.Fatalf("field %s index cap = %d, want len %d (clipped)", f.key, cap(f.index), len(f.index))
		}
	}
}

func TestPlanFileFieldIgnoresNonFormTags(t *testing.T) {
	assertPlanHasSources(t, reflect.TypeFor[struct {
		Avatar *multipart.FileHeader `header:"X-Avatar"`
	}](), false)
	assertPlanHasSources(t, reflect.TypeFor[struct {
		Files []*multipart.FileHeader `path:"files"`
	}](), false)

	p, err := PlanFor(reflect.TypeFor[struct {
		Avatar *multipart.FileHeader `form:"avatar" cookie:"c"`
	}]())
	if err != nil || len(p.files) != 1 || len(p.fields[1]) != 0 {
		t.Fatalf("err=%v files=%d cookie=%d, want nil/1/0", err, len(p.files), len(p.fields[1]))
	}
}

func TestPlanRejectsInvalidCookieName(t *testing.T) {
	withCookie := func(name string) reflect.Type {
		return reflect.StructOf([]reflect.StructField{{
			Name: "Value",
			Type: reflect.TypeFor[string](),
			Tag:  reflect.StructTag(`cookie:"` + name + `"`),
		}})
	}

	if _, err := PlanFor(withCookie("a!#$%&'*+-.^_`|~09AZaz")); err != nil {
		t.Fatalf("PlanFor(allowed token chars) = %v, want nil", err)
	}
	for _, name := range []string{"bad name", "bad;name", "bad=name", "会话", `bad\tname`} {
		if _, err := PlanFor(withCookie(name)); err == nil || !strings.HasPrefix(err.Error(), "bind: field ") || !strings.Contains(err.Error(), "invalid cookie name") {
			t.Errorf("PlanFor(cookie %q) = %v, want bind: field ... invalid cookie name", name, err)
		}
	}

	var dst struct {
		SID string `cookie:"bad name" form:"sid"`
	}
	if err := Decode(httptest.NewRequest(http.MethodGet, "/?sid=ok", nil), &dst, nil, nil); err == nil || !strings.Contains(err.Error(), "invalid cookie name") {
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

// TestScanDiamondPruningBounded 锁定 scan 的同层 2-copy 剪枝上限。
func TestScanDiamondPruningBounded(t *testing.T) {
	const depth = 12
	leafA := reflect.StructOf([]reflect.StructField{{Name: "X", Type: reflect.TypeFor[int]()}})
	leafB := reflect.StructOf([]reflect.StructField{{Name: "Y", Type: reflect.TypeFor[int]()}})
	top := buildDiamond(depth, leafA, leafB)

	if p := scan(top); p.err != nil || p.HasSources() {
		t.Fatalf("scan err = %v, sources = %v; want a conflict-free plan without sources", p.err, p.HasSources())
	}
	if allocs := testing.AllocsPerRun(3, func() { _ = scan(top) }); allocs > 200 {
		t.Fatalf("scan allocated %.0f times for a %d-level conflict-free diamond, want <= 200 (2-copy pruning may be missing)", allocs, depth)
	}
}

// 同形无环对照：字段、深度与标签分别对齐 SelfCycleNode 与 MutualCycleA，只去掉回边。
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

// TestScanCycleQueueBounded 锁定 j < end 剪枝：自环/互环结构命中 q[:end] 已扫类型时必须直接跳过入队。
func TestScanCycleQueueBounded(t *testing.T) {
	for _, tc := range []struct {
		name     string
		typ      reflect.Type
		baseline reflect.Type
	}{
		{"self cycle", reflect.TypeFor[SelfCycleNode](), reflect.TypeFor[SelfCycleControl]()},
		{"mutual cycle", reflect.TypeFor[MutualCycleA](), reflect.TypeFor[MutualCycleControlA]()},
	} {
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

// TestPlanScanLayerSeenBounds 覆盖 scan 原地分区查重的 3 个可观测边界，外加 1 个只省 seen 容量的去重 guard。
func TestPlanScanLayerSeenBounds(t *testing.T) {
	type pageTagged struct {
		Page int `form:"page"`
	}
	type pagePlain struct{ Page int }
	type otherPlain struct{ Other int }
	type yTagged struct {
		Y int `form:"y"`
	}
	type xPlain struct{ X int }
	type plainAndY struct {
		Plain int
		Y     int `form:"y"`
	}
	type plainOnly struct{ Plain int }

	t.Run("non-last untagged sibling conflicts with tagged sibling when base > 0", func(t *testing.T) {
		assertPlanErr(t, reflect.TypeFor[struct {
			Outer int
			pageTagged
			pagePlain
			otherPlain
		}](), "ambiguous embedded field")
	})

	for _, tc := range []struct {
		name       string
		typ        reflect.Type
		wantFormFs int
	}{
		{"last untagged sibling shadowed by outer field", reflect.TypeFor[struct {
			X int `form:"x"`
			yTagged
			xPlain
		}](), 2},
		{"last untagged sibling sharing untagged name", reflect.TypeFor[struct {
			plainAndY
			plainOnly
		}](), 1},
		{"non-last untagged sibling sharing untagged name", reflect.TypeFor[struct {
			plainOnly
			p2 struct{ Plain int }
			otherPlain
		}](), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := PlanFor(tc.typ)
			if err != nil {
				t.Fatalf("PlanFor err = %v, want nil", err)
			}
			if len(p.fields[0]) != tc.wantFormFs {
				t.Fatalf("len(fields[0]) = %d, want %d", len(p.fields[0]), tc.wantFormFs)
			}
		})
	}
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
	for _, tc := range []struct {
		name string
		typ  reflect.Type
	}{
		{"Flat", reflect.TypeFor[benchFlat]()},
		{"SingleEmbed", reflect.TypeFor[benchSingleEmbed]()},
		{"MultiSibling", reflect.TypeFor[benchMultiSibling]()},
		{"BigOuterBackfill", reflect.TypeFor[benchBigOuterBackfill]()},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				benchPlanSink = scan(tc.typ)
			}
		})
	}
}
