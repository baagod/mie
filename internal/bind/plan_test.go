package bind

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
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

		var gotRecs []oracleRec
		for b := range got.fields {
			for _, f := range got.fields[b] {
				if cap(f.index) != len(f.index) {
					t.Fatalf("case %d: field %s index cap=%d != len=%d (aliasing risk)", c, f.name, cap(f.index), len(f.index))
				}
				full := append([]int{int(f.index0)}, f.index...)
				gotRecs = append(gotRecs, oracleRec{bucket: b, name: f.name, key: f.key, path: full})
			}
		}

		if len(gotRecs) != len(wantRecs) {
			t.Fatalf("case %d: got %d bound fields, want %d\ngot:  %v\nwant: %v", c, len(gotRecs), len(wantRecs), gotRecs, wantRecs)
		}
		for _, wr := range wantRecs {
			found := slices.ContainsFunc(gotRecs, func(gr oracleRec) bool {
				return gr.bucket == wr.bucket && gr.name == wr.name && gr.key == wr.key && slices.Equal(gr.path, wr.path)
			})
			if !found {
				t.Fatalf("case %d: missing oracle field %+v in scan output %v", c, wr, gotRecs)
			}
		}
	}

	if ambCount == 0 || okCount == 0 {
		t.Fatalf("generator coverage too narrow: ok=%d ambiguous=%d", okCount, ambCount)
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
