package bind

import (
	"errors"
	"net/textproto"
	"reflect"
	"slices"

	"github.com/baagod/mie/internal/xsync"
)

const (
	tagPath   = "path"
	tagHeader = "header"
	tagForm   = "form"
	tagCookie = "cookie"
)

// plans 按 IN 的元素类型缓存方案：类型集合编译期固定，条目有界，不淘汰。
var plans xsync.Map[reflect.Type, *Plan]

// Plan 是 IN 类型的只读绑定方案，存入后不再修改。
// 执行顺序由 Decode 固定为：form < cookie < header < path（信任等级从低到高，后写覆盖先写）。
type Plan struct {
	form   [2][]field // 0=文本字段，1=文件字段（文本校验先于大文件解析早退）
	cookie []field
	header []field
	path   []field
	err    error
}

// HasSources 报告该绑定方案是否包含任何位置来源（form/cookie/header/path）。
func (p *Plan) HasSources() bool {
	return p != nil && len(p.form[0])+len(p.form[1])+len(p.cookie)+len(p.header)+len(p.path) > 0
}

// fail 记录结构体声明错误并返回 p，供 scan 早退且避免在 range Fields 闭包内捕获局部变量逃逸。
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

// scan 像剥洋葱一样，一层一层（按层广度优先 BFS）把结构体里的字段全扫描一遍，
// 提前生成一张“绑定施工图”（*Plan），这样请求来了直接照图填值，不用再做复杂判断。
func scan(t reflect.Type) (p *Plan) {
	p = &Plan{}

	// 如果 IN 根本不是结构体（比如直接传 []string 或 int），它没有子字段，
	// 整个 HTTP Body 就是它的值，位置绑定（query/header/path/cookie）用不上，直接交白卷。
	if t.Kind() != reflect.Struct {
		return p
	}

	// Node 是 BFS 队列里的一个结构体节点（只在 scan 内部临时使用）。
	type Node struct {
		typ      reflect.Type // 当前扫描的结构体类型
		index    []int        // 从根 struct 到当前节点的字段索引路径
		unexpPtr bool         // 路径上是否经过未导出指针匿名嵌入
	}

	// Seen 记录已见过的导出字段名、是否带位置 tag 及所在层级（depth 填进对齐空洞，总大小仍为 24 字节）。
	type Seen struct {
		name  string // 导出字段名
		tag   bool   // 是否带位置 tag
		depth int32  // 所在层级，即 len(node.index)
	}

	// 导出字段名总表（零 map）：按字段所在层级 depth 区分——
	// depth 小于当前层的用来遮蔽更深层同名字段，depth 等于当前层的用来抓同层撞名。
	var seen []Seen

	// 单队列按层 BFS：把 cur、next、visited 三合一进同一个切片 q。
	// q[start:end] 是当前层待扫结构体；q[:end] 是“更浅层 + 本层”已展开过的所有节点（天然充当防环/剪枝表）；
	// 本层发现的匿名嵌入结构体追加到 q[end:]，等本层扫完后自动成为下一层。
	q := []Node{{typ: t}}

	for start, end := 0, 1; start < end; start, end = end, len(q) {
		// 逐个扫描当前层的每一个结构体（range 会先固定 q[start:end] 的切片头，循环内 append(q, ...) 安全无副作用）。
		for _, node := range q[start:end] {
			// 每个结构体算一次当前层号
			depth := int32(len(node.index))

			// 用 NumField/Field 替代 range Fields() 迭代器，避免循环体编译成逃逸闭包拖累 seen/q/end 上堆。
			//goland:noinspection GoFixStdIterators
			for i := range node.typ.NumField() {
				f := node.typ.Field(i)
				// 拼接从根结构体走到当前字段的 “门牌号路径”，比如 [0, 2] 表示 “第 0 个嵌入里的第 2 个字段”。
				// slices.Clip 把切片容量锁死成当前长度，逼着下一层 append 时新开数组，防止兄弟字段互相覆盖路径。
				idx := slices.Clip(append(node.index, f.Index[0]))

				// 先看看这个字段是不是用来接上传文件的（*multipart.FileHeader 或它的切片）。
				isfile := fileKind(f.Type)

				// 准备 4 个格子按顺序装 4 种 tag（0=form, 1=cookie, 2=header, 3=path）；
				// 无论是不是文件字段，都先读 form tag。
				keys := [4]string{f.Tag.Get(tagForm)}

				// 如果不是文件字段，才去读另外 3 种 tag；上传文件只能来自 form，其它 tag 一律当没看见。
				if !isfile {
					keys[1], keys[2], keys[3] = f.Tag.Get(tagCookie), f.Tag.Get(tagHeader), f.Tag.Get(tagPath)
				}

				// 4 个格子里只要有一个不是空字符串，就说明这个字段要参与位置绑定。
				hasTag := keys != [4]string{}

				// 一次查重同时做完浅层遮蔽与同层撞名检查（导出字段无论普通还是匿名嵌入都占一个 Go 字段名）。
				var shadowed bool
				if f.IsExported() {
					if j := slices.IndexFunc(seen, func(s Seen) bool { return s.name == f.Name }); j >= 0 {
						// seen[j].depth < depth 说明被更浅层遮蔽；seen[j].depth == depth 说明在本层撞名了：
						// 只要两家里至少有一家带了位置 tag，就不知道该绑哪个，直接报错。
						// （如果两家都没带 tag，比如菱形嵌入里左右两边都嵌了 Common，这里不报错，留给下面展开后再抓。）
						if seen[j].depth == depth && (seen[j].tag || hasTag) {
							return p.fail(t, f.Name, "ambiguous embedded field")
						}
						shadowed = true
					} else {
						// 第一次见到这个字段名：记录字段名、是否带 tag 以及当前层号。
						seen = append(seen, Seen{name: f.Name, tag: hasTag, depth: depth})
					}
				}

				// 情况一：无位置 tag 的匿名嵌入字段（比如直接写 PageQuery 或 *PageQuery）。
				// 说明用户想把它里面的字段“提拔”到外层来用，只要是结构体且没在更浅层/本层展开过，就追加到队列尾部。
				if f.Anonymous && !hasTag {
					// 取出这个匿名字段的类型，准备看看能不能继续往里剥。
					ft := f.Type
					// 记一下它是不是指针匿名嵌入（比如 *PageQuery）。
					isPtr := ft.Kind() == reflect.Pointer

					// 如果是指针，就拆掉外面的星号，拿到真正指向的类型。
					if isPtr {
						ft = ft.Elem()
					}

					// 只有真正指向结构体（struct）且不在 q[:end] 中的匿名嵌入，才入队留作下一层。
					// 注意：本层新追加的节点都落在 q[end:] 中（即在 q[:end] 之外），所以同深度菱形嵌入（两条路都嵌了 PageQuery）
					// 查 q[:end] 都查不到，会双双入队并在下一层展开时当场抓出同名冲突；
					// 而自引用环、互引用环以及更深层的重复嵌入都会命中 q[:end] 被直接剪枝。
					if ft.Kind() == reflect.Struct && !slices.ContainsFunc(q[:end], func(n Node) bool { return n.typ == ft }) {
						q = append(q, Node{
							typ:   ft,  // 下一层要扫的结构体类型
							index: idx, // 走到它的门牌号路径
							// 只要路径上任意一环经过了 “未导出的指针匿名嵌入”（如 *pageQuery），就打上标记：
							// 因为 Go 反射不允许给未导出指针分配内存（Set 会 panic），后面如果真要绑定里面的字段就得拦下来。
							unexpPtr: node.unexpPtr || (isPtr && !f.IsExported()),
						})
					}

					continue
				}

				// 情况二：普通字段（或打了绑定 tag 的匿名字段，如匿名嵌入 time.Time `form:"at"`）。
				// 未导出、已被外层遮蔽、或没写任何位置 tag 的字段，都不用进施工图，直接跳过。
				if !f.IsExported() || shadowed || !hasTag {
					continue
				}

				// 要绑定位置参数，但来路经过了未导出指针匿名嵌入，运行时没法给那个 nil 指针 new 对象，启动期直接判死刑。
				if node.unexpPtr {
					return p.fail(t, f.Name, "unexported embedded pointer struct cannot bind")
				}

				// 要绑定位置参数，但它既不是上传文件，也不是可解析的标量/切片/TextUnmarshaler（比如 map 或普通 struct），报错。
				if !isfile && !scalarKind(f.Type) {
					return p.fail(t, f.Name, "unsupported binding type "+f.Type.String())
				}

				// 如果声明了 header tag（比如用户写了小写的 "x-tenant-id"），在注册期就一次性规范成 "X-Tenant-Id"，
				// 这样每次请求来了直接拿它查 r.Header map，省掉每次重复转大小写。
				if keys[2] != "" {
					keys[2] = textproto.CanonicalMIMEHeaderKey(keys[2])
				}

				// 把 4 个 tag 格子一一对应到施工图里的 4 个目标切片。
				dst := [4]*[]field{&p.form[0], &p.cookie, &p.header, &p.path}
				// 如果是文件字段，0 号位改放进 form[1]（文件槽位）。
				if isfile {
					dst[0] = &p.form[1]
				}

				// 遍历 4 个格子，哪个格子有值，就把这个字段的门牌号、字段名和 tag 键塞进对应的切片里。
				// （如果一个字段同时写了 form 和 header 两个 tag，就会在两个切片里各留一条记录。）
				// 注册期一次性预判非文件字段的具体类型与位宽，请求期热路径按 kind 直达写入。
				fk, bits := fieldKind(0), uint8(0)
				if !isfile {
					fk, bits = classifyField(f.Type)
				}

				for j, k := range keys {
					if k != "" {
						*dst[j] = append(*dst[j], field{index: idx, name: f.Name, key: k, kind: fk, bits: bits})
					}
				}
			}
		}
	}

	// 全部层扫完没有报错，交出完整的只读施工图。
	return p
}
