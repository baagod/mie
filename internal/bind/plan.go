package bind

import (
	"errors"
	"net/textproto"
	"reflect"
	"slices"

	"github.com/baagod/mie/internal/xsync"
)

const (
	tagForm   = "form"
	tagCookie = "cookie"
	tagHeader = "header"
	tagPath   = "path"
)

// plans 按 IN 的元素类型缓存方案：类型集合编译期固定，条目有界，不淘汰。
var plans xsync.Map[reflect.Type, *Plan]

// Plan 是 IN 类型的只读绑定方案，存入后不再修改。
// fields 按信任等级从低到高固定存放 4 个来源（0=form < 1=cookie < 2=header < 3=path，后写覆盖先写）；files 仅 form 使用。
type Plan struct {
	fields [4][]field
	files  []field
	err    error
}

// HasSources 报告该绑定方案是否包含任何位置来源（form/cookie/header/path）。
func (p *Plan) HasSources() bool {
	if p == nil {
		return false
	}
	return len(p.fields[0])+len(p.files)+len(p.fields[1])+len(p.fields[2])+len(p.fields[3]) > 0
}

// fail 记录结构体声明错误并返回 p，供 scan 统一早退。
func (p *Plan) fail(t reflect.Type, name, msg string) *Plan {
	p.err = errors.New("field " + t.String() + "." + name + ": " + msg)
	return p
}

// PlanFor 取类型的绑定方案；指针按元素类型规划，多层指针是声明错误。并发首批请求可能各自扫描一次，结果一致。
func PlanFor(t reflect.Type) (p *Plan, err error) {
	if t.Kind() == reflect.Pointer {
		if t = t.Elem(); t.Kind() == reflect.Pointer {
			return nil, errors.New("bind: IN must not be a pointer to a pointer")
		}
	}

	if p, _ = plans.Load(t); p == nil {
		p, _ = plans.LoadOrStore(t, scan(t))
	}

	if p.err != nil {
		return nil, p.err
	}

	return
}

// scan 像剥洋葱一样按层广度优先（BFS）扫描结构体字段，
// 提前生成一张只读“绑定施工图”（*Plan），请求期直接照图填值，免去复杂反射判断。
// ⚠️️ 非必要勿动：此处已开启零逃逸 **狂暴模式**，动之前先让 AI 帮你推演一遍不变式。
func scan(t reflect.Type) (p *Plan) {
	// 提前初始化只读方案；若扫描中途报错，错误直接挂在 p.err 上随方案一并缓存。
	p = &Plan{}

	// 非结构体（如 []string、int）没有子字段，位置绑定（form/cookie/header/path）用不上，直接交白卷。
	if t.Kind() != reflect.Struct {
		return p
	}

	// Node 是 BFS 队列里的一个结构体节点（只在 scan 内部临时使用，栈上不逃逸）。
	type Node struct {
		typ      reflect.Type // 当前待扫的结构体类型
		index    []int        // 从根 struct 走到当前节点的字段索引路径
		unexpPtr bool         // 来路上是否经过未导出指针匿名嵌入（如 *pageQuery）
	}

	// Seen 记录已见过的导出字段名与是否带位置 tag（层级边界由循环水位 base 切分）。
	type Seen struct {
		name string // 导出字段名
		tag  bool   // 是否带任意位置 tag
	}

	// 导出字段名总表（零 map，栈上不逃逸）：
	// seen[:base] 为更浅层（用于遮蔽更深层同名字段）；seen[base:] 为本层（用于抓同层撞名冲突）。
	var seen []Seen

	// 单队列三合一按层 BFS：q[start:end] 是当前层待扫结构体；q[:end] 是更浅层与本层已展开节点（防环与深层剪枝表）；
	// 本层发现的匿名嵌入结构体追加到 q[end:]，本层扫完后自动成为下一层。
	q := []Node{{typ: t}}

	// 逐层推进：每层结束后把上一层的 [end:len(q)] 接棒为下一层的 [start:end]，并用 base 记录本层在 seen 中的起始水位。
	for start, end, base := 0, 1, 0; start < end; start, end, base = end, len(q), len(seen) {
		// 切出本层只读窗口，固定切片头，循环内 append(q, ...) 不会影响本层遍历；
		// tagged 标记本层前序兄弟是否写入过带位置 tag 的导出字段（每翻一层清零）。
		layer, tagged := q[start:end], false

		// 依次扫描本层所有结构体节点。
		for n, node := range layer {
			// limit 锁定入节点前的已见边界以跳过同结构体自查；nf 缓存当前结构体字段总数，避免循环与扩容重复调用接口；
			// last 标记是否为本层末尾节点，用于统一决定是否延迟写入 seen。
			limit, nf, last := len(seen), node.typ.NumField(), n+1 == len(layer)

			// 用下标循环替代 range node.typ.Fields() 迭代器，避免循环体编译成逃逸闭包拖累 seen/q/end 上堆。
			for i := range nf {
				// 取出当前结构体的第 i 个直接字段。
				sf := node.typ.Field(i)

				// 普通未导出字段既不占导出名表，也不参与匿名展开或绑定，直接跳过以省去后续 tag 读取。
				if !sf.IsExported() && !sf.Anonymous {
					continue
				}

				// 预先声明 4 种位置 tag 槽位（0=form, 1=cookie, 2=header, 3=path）与文件字段标记。
				keys, isfile := [4]string{}, false

				// 无任何结构体 tag 时直接短路，跳过 4 次 Tag.Get 与 fileKind 调用（hasTag 必为 false，后续也不会读取 isfile）。
				if sf.Tag != "" {
					// 按信任顺序读取 4 种位置 tag（0=form, 1=cookie, 2=header, 3=path）；
					// 先读 form 并判定是否为文件字段，文件字段仅支持 form，非文件字段才继续读其余 3 种 tag。
					keys[0], isfile = sf.Tag.Get(tagForm), fileKind(sf.Type)
					if !isfile {
						keys[1], keys[2], keys[3] = sf.Tag.Get(tagCookie), sf.Tag.Get(tagHeader), sf.Tag.Get(tagPath)
					}
				}

				// hasTag 标记是否声明了任意位置 tag；
				// bind 默认为 false，仅首次见到且带位置 tag 的导出字段才拉成 true。
				hasTag, bind := keys != [4]string{}, false

				// 导出字段（无论普通字段还是匿名嵌入）都占一个 Go 字段名，统一走遮蔽与同层撞名检查。
				if sf.IsExported() {
					// keep 标记是否需要落账（同层后面还有兄弟或已发现下一层）；需要绑定或落账时走主查表路径。
					if keep := !last || len(q) > end; hasTag || keep {
						// 无位置 tag 的导出字段不会绑定，跳过浅层 seen[:base]，仅查本层兄弟 seen[base:limit]；
						// 带位置 tag 的字段从 0 查全表 seen[:limit]，同时判定浅层遮蔽与同层撞名。
						from := base
						if hasTag {
							from = 0
						}
						// 只在 seen[from:limit] 中查重（同结构体字段名由编译器保证唯一，跳过自查）。
						eq := func(s Seen) bool { return s.name == sf.Name }
						if j := slices.IndexFunc(seen[from:limit], eq); j < 0 {
							// 首次见到该导出字段名：带位置 tag 则标记参与绑定；
							// 需要落账时写入 seen，并在带 tag 时点亮本层 tagged。
							if bind = hasTag; keep {
								seen = append(seen, Seen{name: sf.Name, tag: hasTag})
								tagged = tagged || hasTag
							}
						} else if j += from; j >= base && (seen[j].tag || hasTag) {
							// j >= base 说明落在本层区间内（同层撞名）：任一方带位置 tag 即有歧义，直接报错；
							// 若两方都无 tag（如菱形嵌入里左右都嵌了 Common），留给下一层展开后抓内部冲突；
							// 若 j < base 则被更浅层同名字段遮蔽，静默跳过（bind 保持 false）。
							return p.fail(t, sf.Name, "ambiguous embedded field")
						}
					} else if tagged {
						// 不绑定也不落账（!hasTag && !keep）：仅当本层前序兄弟出现过带 tag 字段时才扫 seen[base:limit]，
						// 先用 1 字节 s.tag 短路跳过无 tag 兄弟，命中同名带 tag 兄弟即报同层歧义。
						conflict := func(s Seen) bool { return s.tag && s.name == sf.Name }
						if slices.ContainsFunc(seen[base:limit], conflict) {
							return p.fail(t, sf.Name, "ambiguous embedded field")
						}
					}
				}

				// 命中直接绑定的导出字段：写入施工图后立即早退，把匿名结构体展开逻辑拍平到外层缩进。
				if bind {
					// 要绑定位置参数，但来路经过了未导出指针匿名嵌入，运行时反射 Set 必 panic，注册期直接判死刑。
					if node.unexpPtr {
						return p.fail(t, sf.Name, "unexported embedded pointer struct cannot bind")
					}

					// 栈上构造公共模板：首层下标直存 index0，顶层字段免分配 []int 切片；
					// 匿名嵌入字段改用根路径首下标填 index0，并仅存剩余路径（node.index 已 Clip，append 不会踩踏）。
					f := field{index0: int32(i), name: sf.Name, key: keys[0]}
					if len(node.index) > 0 {
						f.index0, f.index = int32(node.index[0]), slices.Clip(append(node.index[1:], i))
					}

					// 文件字段只绑 form，直接写入 p.files 后早退，跳过文本校验与标量预分类。
					if isfile {
						p.files = append(p.files, f)
						continue
					}

					// 文本位置参数必须是可解析的标量、切片/数组或 TextUnmarshaler（拒绝 map 或普通 struct）；
					// 一次性完成合法性校验与类型位宽预判，请求期热路径按 kind 直达写入。
					if f.kind, f.bits = classifyField(sf.Type); f.kind == kindInvalid {
						return p.fail(t, sf.Name, "unsupported binding type "+sf.Type.String())
					}

					// 注册期一次性规范化 header 键（省掉非 header 字段的跨包调用），省掉请求期重复转大小写。
					if keys[2] != "" {
						keys[2] = textproto.CanonicalMIMEHeaderKey(keys[2])
					}

					// 按 0=form < 1=cookie < 2=header < 3=path 写入对应来源桶（同一字段可声明多个来源 tag）。
					for j, k := range keys {
						if k != "" {
							f.key = k
							p.fields[j] = append(p.fields[j], f)
						}
					}

					// 当前字段绑定收工，跳过后续匿名嵌入结构体展开逻辑。
					continue
				}

				// 不参与直接绑定的字段统一收口：只有 “无位置 tag 的匿名嵌入结构体” 需要入队继续往里剥，其余直接跳过。
				// 非匿名字段或带位置 tag 的匿名字段（被外层遮蔽或未导出）均不展开。
				if !sf.Anonymous || hasTag {
					continue
				}

				// 取出匿名字段类型并继承上游的未导出指针标记。
				ft, unexpPtr := sf.Type, node.unexpPtr
				// 若为指针匿名嵌入 (如 *PageQuery、*pageQuery)，拆掉一层指针并记录是否经过未导出指针。
				if ft.Kind() == reflect.Pointer {
					ft, unexpPtr = ft.Elem(), unexpPtr || !sf.IsExported()
				}

				// 仅展开指向结构体的匿名嵌入（忽略接口或非结构体匿名类型）。
				if ft.Kind() != reflect.Struct {
					continue
				}

				// 闭包会被内联进标准库 slices.IndexFunc / ContainsFunc，不逃逸。
				// 命中 q[:end]（环或更浅/本层已展开）或下一层 q[end:] 已入队 2 次时直接剪枝：
				// 留足 2 份给下一层抓同层菱形冲突，同时把多层菱形的队列规模锁死在 <= 2V，防 2^N 爆炸。
				eq := func(x Node) bool { return x.typ == ft }
				if j := slices.IndexFunc(q, eq); j >= 0 && (j < end || slices.ContainsFunc(q[j+1:], eq)) {
					continue
				}

				// 本层末尾节点首次触发下一层入队：此时才确认后续存在更深层，
				// 补齐 [0:i) 漏记前缀与当前 sf，紧接着 q 入队后 len(q) > end 成立，后续 i+1.. 全由上方直写。
				if last && len(q) == end {
					// 排除 “仅含单个未导出嵌入” 的零导出场景后，按字段总数上界一次扩容（余量供深层复用）。
					if nf > 1 || sf.IsExported() {
						seen = slices.Grow(seen, nf)
					}
					// 仅回头补录触发点之前漏记的 [0:i) 导出字段名（匿名嵌入在第 0 位时执行 0 次）。
					//goland:noinspection GoFixStdIterators
					for k := range i {
						if prev := node.typ.Field(k); prev.IsExported() {
							seen = append(seen, Seen{name: prev.Name})
						}
					}
					// 若当前入队的匿名嵌入字段本身为导出字段，顺手补录（翻层后只用于遮蔽，无需 tag）。
					if sf.IsExported() {
						seen = append(seen, Seen{name: sf.Name})
					}
				}

				// 仅在真正入队时才拼接并 Clip 索引路径，防止兄弟节点共享底层数组互相踩踏。
				q = append(q, Node{typ: ft, index: slices.Clip(append(node.index, i)), unexpPtr: unexpPtr})
			}
		}
	}

	// 全部层级扫完无误，交出完整的只读施工图。
	return p
}
