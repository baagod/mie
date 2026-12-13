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
		layer := q[start:end]
		// 遍历当前层的所有结构体（Go range 会先按值固定 q[start:end] 切片头，循环内 append(q, ...) 安全）：
		// last 标记是否为本层末尾节点；exported 统计当前节点导出字段数供末尾按需精准扩容；limit 锁定入节点前的已见边界以跳过自查。
		for n, node := range q[start:end] {
			exported, limit := 0, len(seen)

			// 用 NumField/Field 替代 range Fields() 迭代器，避免循环体编译成逃逸闭包拖累 seen/q/end 上堆。
			//goland:noinspection GoFixStdIterators
			for i := range node.typ.NumField() {
				// 取出当前结构体的第 i 个直接字段。
				sf := node.typ.Field(i)

				// 普通未导出字段既不占导出名表，也不参与匿名展开或绑定，直接跳过。
				if !sf.IsExported() && !sf.Anonymous {
					continue
				}

				// 按信任顺序读取 4 种位置 tag（0=form, 1=cookie, 2=header, 3=path）；
				// 文件字段仅支持 form，其余 3 种位置 tag 一律忽略。
				keys, isfile := [4]string{sf.Tag.Get(tagForm)}, fileKind(sf.Type)
				if !isfile {
					keys[1], keys[2], keys[3] = sf.Tag.Get(tagCookie), sf.Tag.Get(tagHeader), sf.Tag.Get(tagPath)
				}

				// hasTag 标记是否声明了任意位置 tag；bind 默认为 false，仅首次见到且带位置 tag 的导出字段才拉成 true。
				hasTag, bind := keys != [4]string{}, false

				// 导出字段（无论普通字段还是匿名嵌入）都占一个 Go 字段名，统一走遮蔽与同层撞名检查。
				if sf.IsExported() {
					exported++
					if j := slices.IndexFunc(seen[:limit], func(s Seen) bool { return s.name == sf.Name }); j < 0 {
						// 同层后面还有兄弟时当场登记字段名与 hasTag；本层末尾节点暂不写入，待翻层前按需补录。
						if bind = hasTag; n < len(layer) {
							seen = append(seen, Seen{sf.Name, hasTag})
						}
					} else if j >= base && (seen[j].tag || hasTag) {
						// j >= base 说明落在本层区间内（同层撞名）：任一方带位置 tag 即有歧义，直接报错；
						// 若两方都无 tag（如菱形嵌入里左右都嵌了 Common），留给下一层展开后抓内部冲突。
						return p.fail(t, sf.Name, "ambiguous embedded field")
					}
				}

				// 不参与直接绑定的字段统一收口：只有 “无位置 tag 的匿名嵌入结构体” 需要入队继续往里剥，其余直接跳过。
				if !bind {
					if sf.Anonymous && !hasTag {
						// 取出匿名字段类型并继承上游的未导出指针标记。
						ft, unexpPtr := sf.Type, node.unexpPtr
						// 若为指针匿名嵌入 (如 *PageQuery / *pageQuery)，拆掉指针并检查该指针字段本身是否未导出。
						if ft.Kind() == reflect.Pointer {
							ft, unexpPtr = ft.Elem(), unexpPtr || !sf.IsExported()
						}
						// 仅展开指向结构体的匿名嵌入
						if ft.Kind() == reflect.Struct {
							// 闭包会被内联进标准库 slices.IndexFunc / ContainsFunc，不逃逸。
							eq := func(x Node) bool { return x.typ == ft }
							// 命中 q[:end]（环或更浅/本层已展开）直接剪枝；
							// 未见过（j < 0）或仅在下一层 q[end:] 出现过 1 次时入队——
							// 留足 2 份给下一层抓同层菱形冲突，同时把多层菱形的队列规模锁死在 <= 2V，防 2^N 爆炸。
							if j := slices.IndexFunc(q, eq); j < 0 || (j >= end && !slices.ContainsFunc(q[j+1:], eq)) {
								// 仅在真正入队时才拼接并 Clip 索引路径，防止兄弟节点共享底层数组互相踩踏。
								q = append(q, Node{ft, slices.Clip(append(node.index, i)), unexpPtr})
							}
						}
					}
					continue
				}

				// 要绑定位置参数，但来路经过了未导出指针匿名嵌入，运行时反射 Set 必 panic，注册期直接判死刑。
				if node.unexpPtr {
					return p.fail(t, sf.Name, "unexported embedded pointer struct cannot bind")
				}

				// 栈上构造公共模板：首层下标直存 index0，顶层字段免分配 []int 切片；
				// 匿名嵌入字段仅存剩余路径（n.index 已 Clip，n.index[1:] 同样 len == cap，append 不会踩踏）。
				f := field{index0: int32(i), name: sf.Name, key: keys[0]}
				if len(node.index) > 0 {
					f.index0, f.index = int32(node.index[0]), slices.Clip(append(node.index[1:], i))
				}

				// 文件字段只绑 form，直接写入 p.files 后早退，跳过文本校验与标量预分类。
				if isfile {
					p.files = append(p.files, f)
					continue
				}

				// 文本位置参数必须是可解析的标量、切片/数组或 TextUnmarshaler（拒绝 map 或普通 struct）。
				if !scalarKind(sf.Type) {
					return p.fail(t, sf.Name, "unsupported binding type "+sf.Type.String())
				}

				// 注册期一次性规范化 header 键（空串时零分配直返 ""），省掉请求期重复转大小写。
				keys[2] = textproto.CanonicalMIMEHeaderKey(keys[2])

				// 注册期一次性预判字段具体类型与位宽，请求期热路径按 kind 直达写入。
				f.kind, f.bits = classifyField(sf.Type)

				// 按 0=form < 1=cookie < 2=header < 3=path 写入对应来源桶（同一字段可声明多个来源 tag）。
				for j, k := range keys {
					if k != "" {
						f.key = k
						p.fields[j] = append(p.fields[j], f)
					}
				}
			}

			// 本层末尾节点扫完后，仅当确实存在下一层且含导出字段时，
			// 按 exported 精准扩容一次并补录字段名（翻层后只用于遮蔽，无需 tag）。
			if len(q) > end && n+1 == len(layer) && exported > 0 {
				seen = slices.Grow(seen, exported)
				//goland:noinspection GoFixStdIterators
				for i := range node.typ.NumField() {
					if sf := node.typ.Field(i); sf.IsExported() {
						seen = append(seen, Seen{name: sf.Name})
					}
				}
			}
		}
	}

	// 全部层级扫完无误，交出完整的只读施工图。
	return p
}
