// Package haz 是 Haz v0.3.1 的参考解释器（综合版）。
//
// 用法：
//
//	haz.Register("db/save", haz.Write, fn)   // 1. 先注册宿主操作
//	m, err := haz.Load(src)                  // 2. 再加载：全部静态检查在这里完成
//	r := m.Run("main", haz.Options{Grant: []string{"db/*"}}, args...)
//
// 内部用 panic 表示失败（失败会中止整个执行），在 Load / Run 边界统一转成 error。

package haz

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// ───────────────────────── 1. 值 ─────────────────────────

// Value 是 Haz 值：nil、bool、int64、float64（非整数值）、string、Symbol、
// *Table、*Func、*Handle。
type Value = any

// Symbol 是 'name 形式的符号。
type Symbol string

// Handle 是宿主交给程序的不透明值。
type Handle struct{ V any }

// Table 是不可变的表：一段序列加一组命名项。
type Table struct {
	seq   []Value
	named map[string]Value
}

const two63 = 9223372036854775808.0

func normNum(f float64) (Value, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, errors.New("NaN 和 Inf 不是 Haz 数字")
	}
	if f == math.Trunc(f) && f >= -two63 && f < two63 {
		return int64(f), nil
	}
	return f, nil
}

func checkValue(v Value) error {
	switch x := v.(type) {
	case nil, bool, int64, string, Symbol, *Table, *Func, *Handle:
		return nil
	case float64:
		n, err := normNum(x)
		if err != nil {
			return err
		}
		if _, isInt := n.(int64); isInt {
			return fmt.Errorf("数字 %v 没有规范化为整数", x)
		}
		return nil
	}
	return fmt.Errorf("%T 不是 Haz 值", v)
}

// NewTable 构造表。序列中不能有 nil；值为 nil 的命名项会被省略。
func NewTable(seq []Value, named map[string]Value) (*Table, error) {
	t := &Table{seq: make([]Value, 0, len(seq)), named: make(map[string]Value, len(named))}
	for i, v := range seq {
		if v == nil {
			return nil, fmt.Errorf("序列第 %d 项是 nil（序列不能含 nil）", i)
		}
		if err := checkValue(v); err != nil {
			return nil, err
		}
		t.seq = append(t.seq, v)
	}
	for k, v := range named {
		if v == nil {
			continue
		}
		if err := checkValue(v); err != nil {
			return nil, err
		}
		t.named[k] = v
	}
	return t, nil
}

func (t *Table) Len() int { return len(t.seq) }

func (t *Table) At(i int) Value {
	if i < 0 || i >= len(t.seq) {
		return nil
	}
	return t.seq[i]
}

func (t *Table) Get(key string) Value { return t.named[key] }

func (t *Table) Keys() []string {
	ks := make([]string, 0, len(t.named))
	for k := range t.named {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func (t *Table) Seq() []Value { return append([]Value(nil), t.seq...) }

// NewList 构造只有序列部分的表。每个元素先经 FromGo 转换和校验；
// 遇到 nil 或无效值时 panic（这属于宿主代码的编程错误）。（v0.3.1 新增）
func NewList(items ...any) *Table {
	seq := make([]Value, len(items))
	for i, x := range items {
		v, err := FromGo(x)
		if err != nil {
			panic(fmt.Sprintf("haz.NewList：第 %d 项：%v", i, err))
		}
		if v == nil {
			panic(fmt.Sprintf("haz.NewList：第 %d 项是 nil（序列不能含 nil）", i))
		}
		seq[i] = v
	}
	return &Table{seq: seq, named: map[string]Value{}}
}

// FromGo 把宿主值转换为 Haz 值，并统一校验（NaN/Inf、未规范化的数、非法 UTF-8、序列中的 nil）。
func FromGo(x any) (Value, error) {
	switch v := x.(type) {
	case nil:
		return nil, nil
	case bool, int64, Symbol, *Table, *Handle, *Func:
		return v, nil
	case int:
		return int64(v), nil
	case int8:
		return int64(v), nil
	case int16:
		return int64(v), nil
	case int32:
		return int64(v), nil
	case uint8:
		return int64(v), nil
	case uint16:
		return int64(v), nil
	case uint32:
		return int64(v), nil
	case uint:
		if uint64(v) > math.MaxInt64 {
			return nil, fmt.Errorf("整数 %d 超出 int64 范围", v)
		}
		return int64(v), nil
	case uint64:
		if v > math.MaxInt64 {
			return nil, fmt.Errorf("整数 %d 超出 int64 范围", v)
		}
		return int64(v), nil
	case float32:
		return normNum(float64(v))
	case float64:
		return normNum(v)
	case string:
		if !utf8.ValidString(v) {
			return nil, errors.New("字符串不是合法的 UTF-8")
		}
		return v, nil
	case []any:
		seq := make([]Value, len(v))
		for i, e := range v {
			c, err := FromGo(e)
			if err != nil {
				return nil, fmt.Errorf("第 %d 项：%w", i, err)
			}
			seq[i] = c
		}
		t, err := NewTable(seq, nil)
		if err != nil {
			return nil, err
		}
		return t, nil
	case []string:
		seq := make([]Value, len(v))
		for i, e := range v {
			c, err := FromGo(e)
			if err != nil {
				return nil, fmt.Errorf("第 %d 项：%w", i, err)
			}
			seq[i] = c
		}
		t, err := NewTable(seq, nil)
		if err != nil {
			return nil, err
		}
		return t, nil
	case map[string]any:
		m := make(map[string]Value, len(v))
		for k, e := range v {
			c, err := FromGo(e)
			if err != nil {
				return nil, fmt.Errorf("键 %s：%w", k, err)
			}
			m[k] = c
		}
		t, err := NewTable(nil, m)
		if err != nil {
			return nil, err
		}
		return t, nil
	}
	return nil, fmt.Errorf("%T 不能转换为 Haz 值", x)
}

// Show 返回值的文本形式（命名项按键排序）。
func Show(v Value) string {
	var b strings.Builder
	writeVal(&b, v)
	return b.String()
}

func writeVal(b *strings.Builder, v Value) {
	switch x := v.(type) {
	case nil:
		b.WriteString("nil")
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case int64:
		b.WriteString(strconv.FormatInt(x, 10))
	case float64:
		b.WriteString(strconv.FormatFloat(x, 'g', -1, 64))
	case string:
		b.WriteString(strconv.Quote(x))
	case Symbol:
		b.WriteString("'" + string(x))
	case *Table:
		b.WriteByte('[')
		first := true
		sep := func() {
			if !first {
				b.WriteByte(' ')
			}
			first = false
		}
		for _, e := range x.seq {
			sep()
			writeVal(b, e)
		}
		for _, k := range x.Keys() {
			sep()
			b.WriteString(k + ": ")
			writeVal(b, x.named[k])
		}
		b.WriteByte(']')
	case *Func:
		b.WriteString(x.String())
	case *Handle:
		b.WriteString("<handle>")
	default:
		fmt.Fprintf(b, "<%T>", v)
	}
}

// Equal 是结构相等；func、proc、handle 按身份比较。
func Equal(a, b Value) bool {
	if x, ok := a.(*Table); ok {
		y, ok := b.(*Table)
		if !ok || len(x.seq) != len(y.seq) || len(x.named) != len(y.named) {
			return false
		}
		for i := range x.seq {
			if !Equal(x.seq[i], y.seq[i]) {
				return false
			}
		}
		for k, v := range x.named {
			w, ok := y.named[k]
			if !ok || !Equal(v, w) {
				return false
			}
		}
		return true
	}
	return a == b
}

func typeName(v Value) string {
	switch x := v.(type) {
	case nil:
		return "nil"
	case bool:
		return "bool"
	case int64, float64:
		return "number"
	case string:
		return "string"
	case Symbol:
		return "symbol"
	case *Table:
		return "table"
	case *Func:
		if x.IsProc() {
			return "proc"
		}
		return "func"
	case *Handle:
		return "handle"
	}
	return fmt.Sprintf("%T", v)
}

// ───────────────────────── 2. 宿主操作 ─────────────────────────

type Effect uint8

const (
	unknownEffect Effect = iota
	Read
	Write
)

func (e Effect) String() string {
	switch e {
	case Read:
		return "read"
	case Write:
		return "write"
	}
	return "unknown"
}

// HostFunc 接收一张参数表：位置参数在序列里，命名参数在命名项里。
type HostFunc func(ctx context.Context, args *Table) (any, error)

type Op struct {
	name     string
	effect   Effect
	fn       HostFunc
	parallel bool
}

// Parallel 声明该读操作可以与批次中的其他并行读操作同时执行。
// 请在 Load / Run 之前调用。
func (o *Op) Parallel() *Op { o.parallel = true; return o }

var (
	regMu    sync.RWMutex
	registry = map[string]*Op{}
)

// Register 注册宿主操作。必须在 Load 之前调用（Load 会检查字面上出现的操作）。
func Register(name string, eff Effect, fn HostFunc) *Op {
	ns, op, ok := strings.Cut(name, "/")
	if !ok || ns == "" || op == "" {
		panic(fmt.Sprintf("haz.Register：操作名 %q 必须形如 命名空间/操作", name))
	}
	if eff != Read && eff != Write {
		panic("haz.Register：effect 必须是 haz.Read 或 haz.Write")
	}
	o := &Op{name: name, effect: eff, fn: fn}
	regMu.Lock()
	registry[name] = o
	regMu.Unlock()
	return o
}

func lookupOp(name string) *Op {
	regMu.RLock()
	defer regMu.RUnlock()
	return registry[name]
}

type notStarted struct{ err error }

func (e notStarted) Error() string { return e.err.Error() }
func (e notStarted) Unwrap() error { return e.err }

// NotStarted 包装宿主错误，表示这次写操作确定没有生效（状态记为 not-started）。
// 未包装的错误一律视为"可能已生效"（状态 unknown）。
func NotStarted(err error) error { return notStarted{err} }

func isNotStarted(err error) bool {
	var ns notStarted
	return errors.As(err, &ns)
}

// 写操作状态（§7.4）
const (
	StatusDone       = "done"
	StatusNotStarted = "not-started"
	StatusUnknown    = "unknown"
)

// Halt 由宿主操作以 panic(haz.Halt{Code: n}) 抛出，表示程序请求立即正常结束。
// 这次写操作记为 done；整个执行中止，Run 返回的 Result.Halt 不为 nil。（v0.3.1 新增）
type Halt struct{ Code int }

// ───────────────────────── 3. 词法 ─────────────────────────

type loadError struct {
	line int
	msg  string
}

func (e *loadError) Error() string { return fmt.Sprintf("第 %d 行：%s", e.line, e.msg) }

func lerr(line int, format string, a ...any) *loadError {
	return &loadError{line, fmt.Sprintf(format, a...)}
}

type token struct {
	kind byte // ( ) [ ] { }、'"' 字符串、'a' 原子
	s    string
	line int
}

func isDelim(c byte) bool { return strings.IndexByte("()[]{};\"", c) >= 0 }

func lex(src string) []token {
	if !utf8.ValidString(src) {
		panic(lerr(1, "源文件不是合法的 UTF-8"))
	}
	var ts []token
	line := 1
	for i := 0; i < len(src); {
		c := src[i]
		r, size := utf8.DecodeRuneInString(src[i:])
		switch {
		case c == '\n':
			line++
			i++
		case unicode.IsSpace(r): // 包括全角空格 U+3000、不换行空格
			i += size
		case c == ';':
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case strings.IndexByte("()[]{}", c) >= 0:
			ts = append(ts, token{kind: c, s: string(c), line: line})
			i++
		case c == '"':
			j := i + 1
			for j < len(src) && src[j] != '"' {
				if src[j] == '\\' {
					j++
				}
				j++
			}
			if j >= len(src) {
				panic(lerr(line, "字符串没有结束"))
			}
			s, err := strconv.Unquote(src[i : j+1])
			if err != nil || !utf8.ValidString(s) {
				panic(lerr(line, "字符串字面量无效（多行请用 \\n）"))
			}
			ts = append(ts, token{kind: '"', s: s, line: line})
			i = j + 1
		default:
			j := i
			for j < len(src) {
				r, n := utf8.DecodeRuneInString(src[j:])
				if unicode.IsSpace(r) || (r < utf8.RuneSelf && isDelim(byte(r))) {
					break
				}
				j += n
			}
			s := src[i:j]
			if strings.ContainsAny(s, "：（）［］｛｝；，“”‘’") {
				panic(lerr(line, "%s 中含全角标点或中文引号，请改用半角（: ( ) [ ] { } ; \" '）", s))
			}
			ts = append(ts, token{kind: 'a', s: s, line: line})
			i = j
		}
	}
	return ts
}

// ───────────────────────── 4. 语法树与解析 ─────────────────────────

type node interface{ pos() int }

type nLit struct {
	v    Value
	line int
}
type nRef struct {
	name string
	line int
}
type nPath struct {
	base  string
	parts []string
	line  int
}
type nTable struct {
	items []item
	line  int
}
type nCall struct {
	head node
	args []item
	line int
}
type nBang struct {
	x    node
	line int
}

// nFunc 表示 func、proc 和块 {…}（块是无参 func）。
type nFunc struct {
	proc  bool
	block bool
	body  *body
	line  int
	name  string
}

func (n *nLit) pos() int   { return n.line }
func (n *nRef) pos() int   { return n.line }
func (n *nPath) pos() int  { return n.line }
func (n *nTable) pos() int { return n.line }
func (n *nCall) pos() int  { return n.line }
func (n *nBang) pos() int  { return n.line }
func (n *nFunc) pos() int  { return n.line }

type item struct {
	key  string // 空串表示位置项
	x    node
	line int
}

type param struct {
	name  string
	named bool
	def   Value
}

type body struct {
	params  []param
	nparams int
	binds   []item
	steps   []node
	proc    bool
	names   map[string]int // 名字 → 槽位（参数在前，命名项在后）
	deps    [][]int        // 命名项 → 直接依赖的命名项
	order   []int          // 拓扑序
	anc     [][]bool       // anc[i][j]：j 必定在 i 之前完成
}

type parser struct {
	ts  []token
	i   int
	eof int
}

func newParser(src string) *parser {
	return &parser{ts: lex(src), eof: strings.Count(src, "\n") + 1}
}

func (p *parser) peek() token {
	if p.i < len(p.ts) {
		return p.ts[p.i]
	}
	return token{kind: 0, s: "文件结尾", line: p.eof}
}

func (p *parser) next() token {
	t := p.peek()
	if p.i < len(p.ts) {
		p.i++
	}
	return t
}

func (p *parser) expect(k byte) {
	if t := p.next(); t.kind != k {
		panic(lerr(t.line, "这里需要 %c，却遇到 %s", k, t.s))
	}
}

func isKey(t token) bool { return t.kind == 'a' && len(t.s) > 1 && strings.HasSuffix(t.s, ":") }

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func looksNumeric(s string) bool {
	if s == "" {
		return false
	}
	return isDigit(s[0]) || ((s[0] == '-' || s[0] == '+') && len(s) > 1 && isDigit(s[1]))
}

func checkName(k string, line int) {
	switch {
	case k == "" || strings.ContainsAny(k, ".:'/"):
		panic(lerr(line, "%q 不是合法的名字（名字里不能有 . : ' /）", k))
	case k == "nil" || k == "true" || k == "false" || k == "func" || k == "proc" || k == "!":
		panic(lerr(line, "%s 是保留字，不能用作名字", k))
	case looksNumeric(k):
		panic(lerr(line, "%s 看起来像数字，不能用作名字", k))
	}
}

func (p *parser) expr() node {
	t := p.next()
	switch t.kind {
	case 0:
		panic(lerr(t.line, "表达式不完整：意外的文件结尾"))
	case '"':
		return &nLit{v: t.s, line: t.line}
	case '[':
		return &nTable{items: p.items(']', t.line), line: t.line}
	case '{':
		b := p.bodyItems('}', t.line)
		if len(b.steps) != 1 {
			panic(lerr(t.line, "块 {…} 必须恰好有一个位置项（结果），现在有 %d 个", len(b.steps)))
		}
		return &nFunc{block: true, body: b, line: t.line}
	case '(':
		h := p.peek()
		if h.kind == 'a' {
			switch h.s {
			case "func", "proc":
				p.next()
				return p.funcLit(h.s == "proc", t.line)
			case "!":
				p.next()
				x := p.expr()
				if p.peek().kind != ')' {
					panic(lerr(t.line, "(! …) 里只能有一个表达式"))
				}
				p.next()
				return &nBang{x: x, line: t.line}
			}
		}
		if h.kind == ')' {
			panic(lerr(t.line, "空的调用 ()"))
		}
		head := p.expr()
		return &nCall{head: head, args: p.items(')', t.line), line: t.line}
	case ')', ']', '}':
		panic(lerr(t.line, "多余的 %s", t.s))
	}
	return p.atom(t)
}

func (p *parser) atom(t token) node {
	s := t.s
	if strings.HasSuffix(s, ":") {
		panic(lerr(t.line, "键 %s 只能出现在表、调用、体或模块顶层", s))
	}
	switch s {
	case "nil":
		return &nLit{v: nil, line: t.line}
	case "true":
		return &nLit{v: true, line: t.line}
	case "false":
		return &nLit{v: false, line: t.line}
	case "!":
		panic(lerr(t.line, "! 只能写成 (! 表达式)"))
	}
	if s[0] == '\'' {
		if len(s) == 1 {
			panic(lerr(t.line, "空的 symbol"))
		}
		return &nLit{v: Symbol(s[1:]), line: t.line}
	}
	if looksNumeric(s) {
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			return &nLit{v: i, line: t.line}
		}
		if !strings.ContainsAny(s, ".eE") {
			panic(lerr(t.line, "%s 是无效的整数字面量或超出 int64 范围", s))
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			panic(lerr(t.line, "%s 不是有效的数字", s))
		}
		v, err := normNum(f)
		if err != nil {
			panic(lerr(t.line, "%v", err))
		}
		return &nLit{v: v, line: t.line}
	}
	if strings.Contains(s, ".") && s != "." {
		parts := strings.Split(s, ".")
		for _, q := range parts {
			if q == "" {
				panic(lerr(t.line, "路径 %s 中有空段", s))
			}
		}
		return &nPath{base: parts[0], parts: parts[1:], line: t.line}
	}
	return &nRef{name: s, line: t.line}
}

func (p *parser) items(end byte, line int) []item {
	var out []item
	seen := map[string]bool{}
	for {
		t := p.peek()
		if t.kind == end {
			p.next()
			return out
		}
		if t.kind == 0 {
			panic(lerr(line, "缺少与第 %d 行配对的 %c", line, end))
		}
		if isKey(t) {
			p.next()
			k := strings.TrimSuffix(t.s, ":")
			if strings.ContainsAny(k, ".:") {
				panic(lerr(t.line, "键 %q 里不能有 . 或 :", k))
			}
			if seen[k] {
				panic(lerr(t.line, "重复的键 %s", k))
			}
			seen[k] = true
			out = append(out, item{key: k, x: p.expr(), line: t.line})
		} else {
			out = append(out, item{x: p.expr(), line: t.line})
		}
	}
}

func (p *parser) bodyItems(end byte, line int) *body {
	b := &body{}
	seen := map[string]bool{}
	for {
		t := p.peek()
		if t.kind == end {
			p.next()
			return b
		}
		if t.kind == 0 {
			panic(lerr(line, "缺少与第 %d 行配对的 %c", line, end))
		}
		if isKey(t) {
			p.next()
			k := strings.TrimSuffix(t.s, ":")
			checkName(k, t.line)
			if seen[k] {
				panic(lerr(t.line, "重复的命名项 %s", k))
			}
			seen[k] = true
			b.binds = append(b.binds, item{key: k, x: p.expr(), line: t.line})
		} else {
			b.steps = append(b.steps, p.expr())
		}
	}
}

func (p *parser) funcLit(proc bool, line int) node {
	kind := "func"
	if proc {
		kind = "proc"
	}
	p.expect('[')
	var params []param
	seen := map[string]bool{}
	for {
		t := p.next()
		if t.kind == ']' {
			break
		}
		if t.kind != 'a' {
			panic(lerr(t.line, "%s 的参数列表里只能是 名字 或 名字: 默认值", kind))
		}
		pr := param{name: t.s}
		if isKey(t) {
			pr.name, pr.named = strings.TrimSuffix(t.s, ":"), true
		}
		checkName(pr.name, t.line)
		if seen[pr.name] {
			panic(lerr(t.line, "重复的参数 %s", pr.name))
		}
		seen[pr.name] = true
		if pr.named {
			v, ok := staticValue(p.expr())
			if !ok {
				panic(lerr(t.line, "参数 %s 的默认值必须是静态数据", pr.name))
			}
			pr.def = v
		}
		params = append(params, pr)
	}
	b := p.bodyItems(')', line)
	b.params, b.nparams = params, len(params)
	for _, bd := range b.binds {
		if seen[bd.key] {
			panic(lerr(bd.line, "命名项 %s 与参数同名", bd.key))
		}
	}
	if !proc && len(b.steps) != 1 {
		panic(lerr(line, "func 体必须恰好有一个位置项（结果），现在有 %d 个", len(b.steps)))
	}
	if proc && len(b.steps) == 0 {
		panic(lerr(line, "proc 体至少要有一个位置项（结果）"))
	}
	return &nFunc{proc: proc, body: b, line: line}
}

func staticValue(n node) (Value, bool) {
	switch x := n.(type) {
	case *nLit:
		return x.v, true
	case *nTable:
		var seq []Value
		named := map[string]Value{}
		for _, it := range x.items {
			v, ok := staticValue(it.x)
			if !ok {
				return nil, false
			}
			if it.key == "" {
				if v == nil {
					panic(lerr(it.line, "序列里不能有 nil"))
				}
				seq = append(seq, v)
			} else {
				named[it.key] = v
			}
		}
		t, err := NewTable(seq, named)
		if err != nil {
			panic(lerr(x.line, "%v", err))
		}
		return t, true
	}
	return nil, false
}

func parseModule(src string) ([]item, map[string]bool) {
	p := newParser(src)
	var defs []item
	seen := map[string]bool{}
	imports := map[string]bool{}
	for p.peek().kind != 0 {
		t := p.next()
		if !isKey(t) {
			panic(lerr(t.line, "模块顶层只能是 名字: 表达式，这里是 %s", t.s))
		}
		k := strings.TrimSuffix(t.s, ":")
		checkName(k, t.line)
		if seen[k] {
			panic(lerr(t.line, "重复的模块项 %s", k))
		}
		seen[k] = true
		x := p.expr()
		if k == "import" { // v0.3.1：交给 parseImport
			parseImport(x, t.line, imports)
			continue
		}
		defs = append(defs, item{key: k, x: x, line: t.line})
	}
	return defs, imports
}

// parseImport 解析 import:。位置项声明效应命名空间；命名项引入代码模块（第 4 步实现）。
// （v0.3.1 新增）
func parseImport(x node, line int, imports map[string]bool) {
	tb, ok := x.(*nTable)
	if !ok {
		panic(lerr(line, "import: 必须是表，如 ['fs 'io]"))
	}
	for _, it := range tb.items {
		var v Value
		lit, isLit := it.x.(*nLit)
		if isLit {
			v = lit.v
		}
		if it.key == "" {
			s, ok := v.(Symbol)
			if !isLit || !ok || strings.Contains(string(s), "/") {
				panic(lerr(it.line, "import 位置项必须是不带 / 的 symbol，如 'fs"))
			}
			imports[string(s)] = true
			continue
		}
		checkName(it.key, it.line)
		switch s := v.(type) {
		case string:
			panic(lerr(it.line, "多文件模块尚未实现（第 4 步）：%s", it.key))
		case Symbol:
			if strings.HasPrefix(string(s), "std/") && len(s) > len("std/") {
				panic(lerr(it.line, "多文件模块尚未实现（第 4 步）：%s", it.key))
			}
		}
		panic(lerr(it.line, "import 命名项 %s 的值必须是路径字符串或 'std/…", it.key))
	}
}

// ───────────────────────── 5. 加载期检查 ─────────────────────────

type checker struct {
	imports map[string]bool
	ops     map[string]bool
	modDefs map[string]node
}

type scope struct {
	parent *scope
	b      *body
	module bool
	cur    int // 正在检查的命名项下标；-1 表示在位置项里
	selfFn int // 允许自引用的命名项（其表达式本身是 func/proc）
	used   []bool
}

// resolve 解析名字，记录依赖与使用情况；返回该名字是否解析到全局内置。
func (c *checker) resolve(name string, sc *scope, line int) bool {
	for s := sc; s != nil; s = s.parent {
		j, ok := s.b.names[name]
		if !ok {
			continue
		}
		if !s.module && j >= s.b.nparams {
			bi := j - s.b.nparams
			if s.cur >= 0 {
				if bi == s.cur {
					if s.selfFn == bi {
						return false
					}
					panic(lerr(line, "命名项 %s 引用了它自己", name))
				}
				s.b.deps[s.cur] = append(s.b.deps[s.cur], bi)
			}
			s.used[bi] = true
		}
		return false
	}
	if _, ok := globals[name]; ok {
		return true
	}
	if strings.Contains(name, "/") {
		panic(lerr(line, "%s 是宿主操作，只能通过请求调用：(! ['%s …])", name, name))
	}
	panic(lerr(line, "未定义的名字 %s", name))
}

func (c *checker) walk(n node, sc *scope, bangOK bool) {
	switch x := n.(type) {
	case *nLit:
	case *nRef:
		c.resolve(x.name, sc, x.line)
	case *nPath:
		if c.resolve(x.base, sc, x.line) && x.base == "core" && coreTable.named[x.parts[0]] == nil {
			panic(lerr(x.line, "core 中没有 %s", x.parts[0]))
		}
	case *nTable:
		for _, it := range x.items {
			c.walk(it.x, sc, false)
		}
	case *nCall:
		c.walk(x.head, sc, false)
		for _, it := range x.args {
			c.walk(it.x, sc, false)
		}
	case *nBang:
		if !bangOK {
			panic(lerr(x.line, "(! …) 只能作为 proc 中命名项或位置项的最外层表达式；func 和块 {…} 里不能有"))
		}
		c.walk(x.x, sc, false)
		c.collectOps(x.x)
	case *nFunc:
		c.body(x, sc)
	}
}

func (c *checker) body(f *nFunc, parent *scope) {
	b := f.body
	b.proc = f.proc
	b.names = map[string]int{}
	for i, p := range b.params {
		b.names[p.name] = i
	}
	for i, bd := range b.binds {
		b.names[bd.key] = b.nparams + i
	}
	b.deps = make([][]int, len(b.binds))
	sc := &scope{parent: parent, b: b, cur: -1, selfFn: -1, used: make([]bool, len(b.binds))}
	for i, bd := range b.binds {
		sc.cur, sc.selfFn = i, -1
		if g, ok := bd.x.(*nFunc); ok && !g.block {
			sc.selfFn = i // 允许局部递归函数引用自己
			if g.name == "" {
				g.name = bd.key
			}
		}
		c.walk(bd.x, sc, f.proc)
	}
	sc.cur, sc.selfFn = -1, -1
	for i, st := range b.steps {
		if f.proc && i < len(b.steps)-1 {
			if _, ok := st.(*nBang); !ok {
				panic(lerr(st.pos(), "proc 的非末位位置项必须是 (! …)"))
			}
		}
		c.walk(st, sc, f.proc)
	}
	for i, u := range sc.used {
		if !u {
			panic(lerr(b.binds[i].line, "命名项 %s 没有被使用（R5）", b.binds[i].key))
		}
	}
	c.order(b)
	if f.proc {
		c.checkR4(b, sc)
	}
}

func (c *checker) order(b *body) {
	n := len(b.binds)
	state := make([]uint8, n)
	b.anc = make([][]bool, n)
	var stack []int
	var visit func(i int)
	visit = func(i int) {
		switch state[i] {
		case 2:
			return
		case 1:
			k := 0
			for stack[k] != i {
				k++
			}
			var names []string
			for _, j := range stack[k:] {
				names = append(names, b.binds[j].key)
			}
			names = append(names, b.binds[i].key)
			panic(lerr(b.binds[i].line, "命名项之间有循环依赖：%s", strings.Join(names, " → ")))
		}
		state[i] = 1
		stack = append(stack, i)
		a := make([]bool, n)
		for _, d := range b.deps[i] {
			visit(d)
			a[d] = true
			for k, v := range b.anc[d] {
				if v {
					a[k] = true
				}
			}
		}
		stack = stack[:len(stack)-1]
		state[i] = 2
		b.anc[i] = a
		b.order = append(b.order, i)
	}
	for i := 0; i < n; i++ {
		visit(i)
	}
}

// checkR4：proc 命名项中静态可知的写操作，两两之间必须有依赖路径。
func (c *checker) checkR4(b *body, sc *scope) {
	var ws []int
	for i, bd := range b.binds {
		if bg, ok := bd.x.(*nBang); ok && c.classify(bg.x, sc) == Write {
			ws = append(ws, i)
		}
	}
	for x := 0; x < len(ws); x++ {
		for y := x + 1; y < len(ws); y++ {
			i, j := ws[x], ws[y]
			if !b.anc[i][j] && !b.anc[j][i] {
				panic(lerr(b.binds[j].line,
					"命名项 %s 与 %s 都包含写操作，但两者之间没有确定先后（R4）：让其中一个引用另一个，或把写操作移到位置项",
					b.binds[i].key, b.binds[j].key))
			}
		}
	}
}

func firstPositional(t *nTable) node {
	for _, it := range t.items {
		if it.key == "" {
			return it.x
		}
	}
	return nil
}

// classify 静态判断 (! x) 的效果：Read、Write，或 unknownEffect（要到运行时才知道）。
func (c *checker) classify(n node, sc *scope) Effect {
	t, ok := n.(*nTable)
	if !ok {
		return unknownEffect
	}
	switch h := firstPositional(t).(type) {
	case nil:
		if len(t.items) == 0 {
			return Read // (! []) 什么也不做
		}
		return c.classifyBatch(t, sc)
	case *nLit:
		if s, ok := h.v.(Symbol); ok {
			if op := lookupOp(string(s)); op != nil {
				return op.effect
			}
		}
	case *nRef:
		if c.isProc(h.name, sc) {
			return Write // proc 可能写，按写处理
		}
	case *nTable:
		return c.classifyBatch(t, sc)
	}
	return unknownEffect
}

func (c *checker) classifyBatch(t *nTable, sc *scope) Effect {
	eff := Read
	for _, it := range t.items {
		switch c.classify(it.x, sc) {
		case Write:
			return Write
		case unknownEffect:
			eff = unknownEffect
		}
	}
	return eff
}

func (c *checker) isProc(name string, sc *scope) bool {
	for s := sc; s != nil; s = s.parent {
		j, ok := s.b.names[name]
		if !ok {
			continue
		}
		if s.module {
			f, ok := c.modDefs[name].(*nFunc)
			return ok && f.proc
		}
		if j < s.b.nparams {
			return false
		}
		f, ok := s.b.binds[j-s.b.nparams].x.(*nFunc)
		return ok && f.proc
	}
	return false
}

// collectOps 检查 (! …) 中字面可见的操作：已注册、命名空间已导入；并记录下来供执行前授权检查。
func (c *checker) collectOps(n node) {
	t, ok := n.(*nTable)
	if !ok {
		return
	}
	switch h := firstPositional(t).(type) {
	case *nLit:
		if s, ok := h.v.(Symbol); ok {
			c.checkOp(string(s), h.line)
		}
	case *nTable, nil:
		for _, it := range t.items { // 批次：检查每一项
			c.collectOps(it.x)
		}
	}
}

func (c *checker) checkOp(name string, line int) {
	ns, _, ok := strings.Cut(name, "/")
	if !ok {
		panic(lerr(line, "请求头 '%s 不是宿主操作名（应形如 'ns/op）", name))
	}
	if lookupOp(name) == nil {
		panic(lerr(line, "未注册的宿主操作 %s（宿主需要先 Register 再 Load）", name))
	}
	if !c.imports[ns] {
		panic(lerr(line, "命名空间 %s 没有在 import: 中声明", ns))
	}
	c.ops[name] = true
}

// Module 是加载并通过检查的模块。
type Module struct {
	frame   *frame
	imports map[string]bool
	ops     []string
}

// Load 解析并检查模块。所有加载期错误都带行号。
func Load(src string) (m *Module, err error) {
	defer func() {
		if r := recover(); r != nil {
			le, ok := r.(*loadError)
			if !ok {
				panic(r)
			}
			m, err = nil, le
		}
	}()
	defs, imports := parseModule(src)
	mb := &body{names: map[string]int{}}
	modDefs := map[string]node{}
	for i, d := range defs {
		mb.names[d.key] = i
		modDefs[d.key] = d.x
	}
	m = &Module{imports: imports, frame: &frame{body: mb, vals: make([]Value, len(defs))}}
	c := &checker{imports: imports, ops: map[string]bool{}, modDefs: modDefs}
	msc := &scope{b: mb, module: true, cur: -1, selfFn: -1}
	for i, d := range defs {
		if f, ok := d.x.(*nFunc); ok && !f.block {
			f.name = d.key
			c.body(f, msc)
			m.frame.vals[i] = &Func{name: d.key, lit: f, env: m.frame}
			continue
		}
		v, ok := staticValue(d.x)
		if !ok {
			panic(lerr(d.line, "模块项 %s 必须是静态数据或 func/proc 定义", d.key))
		}
		m.frame.vals[i] = v
	}
	for op := range c.ops {
		m.ops = append(m.ops, op)
	}
	sort.Strings(m.ops)
	return m, nil
}

// Imports 返回模块 import: 中列出的命名空间（已排序）。
func (m *Module) Imports() []string {
	out := make([]string, 0, len(m.imports))
	for ns := range m.imports {
		out = append(out, ns)
	}
	sort.Strings(out)
	return out
}

// ParseValue 把一段静态 Haz 字面量（数字、字符串、symbol、表）解析成值。
func ParseValue(src string) (v Value, err error) {
	defer func() {
		if r := recover(); r != nil {
			le, ok := r.(*loadError)
			if !ok {
				panic(r)
			}
			v, err = nil, le
		}
	}()
	p := newParser(src)
	e := p.expr()
	if p.peek().kind != 0 {
		return nil, errors.New("字面量后面有多余的内容")
	}
	sv, ok := staticValue(e)
	if !ok {
		return nil, errors.New("不是静态数据")
	}
	return sv, nil
}

// ───────────────────────── 6. 运行时 ─────────────────────────

// Func 是 func、proc、块或内置函数。
type Func struct {
	name    string
	lit     *nFunc
	env     *frame
	builtin func(c *ectx, args []Value, named map[string]Value) (Value, *tailCall)
}

func (f *Func) IsProc() bool { return f.lit != nil && f.lit.proc }

func (f *Func) String() string {
	name := f.name
	if name == "" {
		name = "λ"
	}
	switch {
	case f.builtin != nil:
		return "<func " + name + ">"
	case f.lit.block:
		return "<块>"
	case f.lit.proc:
		return "<proc " + name + ">"
	}
	return "<func " + name + ">"
}

type tailCall struct {
	f     *Func
	args  []Value
	named map[string]Value
}

type frame struct {
	parent *frame
	body   *body
	vals   []Value
}

func (f *frame) lookup(name string) Value {
	for x := f; x != nil; x = x.parent {
		if i, ok := x.body.names[name]; ok {
			return x.vals[i]
		}
	}
	return globals[name]
}

// path 是结构路径的链表（避免深递归时反复拼接字符串）。
type path struct {
	up  *path
	seg string
}

func (p *path) String() string {
	var segs []string
	for q := p; q != nil; q = q.up {
		segs = append(segs, q.seg)
	}
	for i, j := 0, len(segs)-1; i < j; i, j = i+1, j-1 {
		segs[i], segs[j] = segs[j], segs[i]
	}
	return strings.Join(segs, "/")
}

type hazFail struct {
	At, Msg string
	halt    *Halt // v0.3.1：非 nil 表示由 Halt 引起的正常中止
}

func (e *hazFail) Error() string {
	if e.At == "" {
		return e.Msg
	}
	return e.At + "：" + e.Msg
}

type WriteRecord struct {
	Op     string
	At     string
	Status string // done | not-started | unknown
	Error  string
}

type OpRecord struct {
	Op     string
	At     string
	Effect Effect
	OK     bool
}

type runState struct {
	mod    *Module
	grants []string
	mu     sync.Mutex
	writes []WriteRecord
	ops    []OpRecord
}

func (rs *runState) granted(name string) bool {
	for _, g := range rs.grants {
		if g == "*" || g == name {
			return true
		}
		if strings.HasSuffix(g, "/*") && strings.HasPrefix(name, strings.TrimSuffix(g, "*")) {
			return true
		}
	}
	return false
}

func (rs *runState) recordWrite(op, at, status, msg string) {
	rs.mu.Lock()
	rs.writes = append(rs.writes, WriteRecord{op, at, status, msg})
	rs.mu.Unlock()
}

func (rs *runState) recordOp(op, at string, eff Effect, ok bool) {
	rs.mu.Lock()
	rs.ops = append(rs.ops, OpRecord{op, at, eff, ok})
	rs.mu.Unlock()
}

// phase 是一次 proc 命名阶段，用于 R4 的运行时检查。
type phase struct {
	b       *body
	mu      sync.Mutex
	writers []int
}

func (ph *phase) noteWrite(c *ectx, idx int) {
	ph.mu.Lock()
	defer ph.mu.Unlock()
	for _, w := range ph.writers {
		if w != idx && !ph.b.anc[idx][w] && !ph.b.anc[w][idx] {
			c.fail("命名项 %s 与 %s 都执行了写操作，但两者之间没有确定先后（R4，运行时检查）",
				ph.b.binds[w].key, ph.b.binds[idx].key)
		}
	}
	ph.writers = append(ph.writers, idx)
}

type owner struct {
	ph  *phase
	idx int
}

func withOwner(os []owner, o owner) []owner {
	out := make([]owner, len(os)+1)
	copy(out, os)
	out[len(os)] = o
	return out
}

type ectx struct {
	rs     *runState
	ctx    context.Context
	path   *path
	owners []owner // 当前所处的各层 proc 命名项
}

func (c *ectx) at(seg string) *ectx {
	cc := *c
	cc.path = &path{up: c.path, seg: seg}
	return &cc
}

func (c *ectx) fail(format string, a ...any) Value {
	panic(&hazFail{At: c.path.String(), Msg: fmt.Sprintf(format, a...)})
}

func (c *ectx) table(seq []Value, named map[string]Value) *Table {
	t, err := NewTable(seq, named)
	if err != nil {
		c.fail("%v", err)
	}
	return t
}

func (c *ectx) arity(name string, a []Value, n int) {
	if len(a) != n {
		c.fail("%s 需要 %d 个参数，得到 %d 个", name, n, len(a))
	}
}

func (c *ectx) callable(what string, v Value) *Func {
	f, ok := v.(*Func)
	if !ok || f.IsProc() {
		c.fail("%s 需要 func 或块，得到 %s", what, typeName(v))
	}
	return f
}

func guard(fn func()) (hf *hazFail) {
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(*hazFail); ok {
				hf = e
				return
			}
			hf = &hazFail{Msg: fmt.Sprintf("解释器内部错误：%v", r)}
		}
	}()
	fn()
	return nil
}

type failBox struct {
	mu  sync.Mutex
	err *hazFail
}

func (f *failBox) set(e *hazFail) {
	f.mu.Lock()
	if f.err == nil {
		f.err = e
	}
	f.mu.Unlock()
}

func (f *failBox) get() *hazFail {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

func (c *ectx) eval(n node, fr *frame) Value {
	v, _ := c.evalT(n, fr, false)
	return v
}

// evalT 求值；tail 为真时，尾位置的调用以 *tailCall 返回，由 invoke 的循环执行（§5.3）。
func (c *ectx) evalT(n node, fr *frame, tail bool) (Value, *tailCall) {
	switch x := n.(type) {
	case *nLit:
		return x.v, nil
	case *nRef:
		return fr.lookup(x.name), nil
	case *nPath:
		v := fr.lookup(x.base)
		for _, p := range x.parts {
			t, ok := v.(*Table)
			if !ok {
				return nil, nil
			}
			if i, err := strconv.Atoi(p); err == nil {
				v = t.At(i)
			} else {
				v = t.named[p]
			}
		}
		return v, nil
	case *nTable:
		seq, named := c.evalItems(x.items, fr)
		return c.table(seq, named), nil
	case *nFunc:
		return &Func{name: x.name, lit: x, env: fr}, nil
	case *nCall:
		hv := c.eval(x.head, fr)
		f, ok := hv.(*Func)
		if !ok {
			return c.fail("%s 不能被调用（类型 %s）", Show(hv), typeName(hv)), nil
		}
		if f.IsProc() {
			return c.fail("%s 不能直接调用，请用 (! [%s …])", f, f.name), nil
		}
		args, named := c.evalItems(x.args, fr)
		if tail {
			return nil, &tailCall{f, args, named}
		}
		return c.invoke(f, args, named), nil
	case *nBang:
		return c.dispatch(c.eval(x.x, fr), tail)
	}
	return c.fail("未知的语法节点 %T", n), nil
}

func (c *ectx) evalItems(items []item, fr *frame) ([]Value, map[string]Value) {
	var seq []Value
	named := map[string]Value{}
	for _, it := range items {
		v := c.eval(it.x, fr)
		if it.key == "" {
			seq = append(seq, v)
		} else {
			named[it.key] = v
		}
	}
	return seq, named
}

// invoke 是 trampoline：尾调用在这里循环，不加深 Go 栈。
func (c *ectx) invoke(f *Func, args []Value, named map[string]Value) Value {
	for {
		if err := c.ctx.Err(); err != nil {
			c.fail("执行已取消：%v", err)
		}
		cc := c
		if f.name != "" {
			cc = c.at(f.name)
		}
		var v Value
		var tc *tailCall
		switch {
		case f.builtin != nil:
			v, tc = f.builtin(cc, args, named)
		case f.lit.proc:
			v, tc = cc.procBody(f, args, named)
		default:
			v, tc = cc.funcBody(f, args, named)
		}
		if tc == nil {
			return v
		}
		f, args, named = tc.f, tc.args, tc.named
	}
}

func (c *ectx) bindParams(f *Func, args []Value, named map[string]Value) *frame {
	b := f.lit.body
	fr := &frame{parent: f.env, body: b, vals: make([]Value, b.nparams+len(b.binds))}
	pos := 0
	for i, p := range b.params {
		if p.named {
			v, ok := named[p.name]
			if !ok || v == nil {
				v = p.def
			}
			fr.vals[i] = v
			continue
		}
		if pos >= len(args) {
			c.fail("%s 缺少参数 %s", f, p.name)
		}
		if args[pos] == nil {
			c.fail("%s 的参数 %s 不能是 nil", f, p.name)
		}
		fr.vals[i] = args[pos]
		pos++
	}
	if pos < len(args) {
		c.fail("%s 只接受 %d 个位置参数，得到 %d 个", f, pos, len(args))
	}
	for k := range named {
		found := false
		for _, p := range b.params {
			if p.named && p.name == k {
				found = true
				break
			}
		}
		if !found {
			c.fail("%s 没有命名参数 %s", f, k)
		}
	}
	return fr
}

func (c *ectx) funcBody(f *Func, args []Value, named map[string]Value) (Value, *tailCall) {
	fr := c.bindParams(f, args, named)
	b := f.lit.body
	for _, i := range b.order {
		fr.vals[b.nparams+i] = c.at(b.binds[i].key).eval(b.binds[i].x, fr)
	}
	return c.evalT(b.steps[0], fr, true)
}

func (c *ectx) procBody(f *Func, args []Value, named map[string]Value) (Value, *tailCall) {
	fr := c.bindParams(f, args, named)
	b := f.lit.body
	if len(b.binds) > 0 {
		c.procPhase(b, fr)
	}
	last := len(b.steps) - 1
	for i := 0; i < last; i++ {
		c.at("#"+strconv.Itoa(i)).eval(b.steps[i], fr)
	}
	return c.at("#"+strconv.Itoa(last)).evalT(b.steps[last], fr, true)
}

// procPhase 按依赖图并发求值 proc 的命名项；任一失败即取消其余并中止。
// （Halt 也走这条路径：hazFail 指针原样传出，halt 信息不会丢失。）
func (c *ectx) procPhase(b *body, fr *frame) {
	ph := &phase{b: b}
	n := len(b.binds)
	ctx, cancel := context.WithCancel(c.ctx)
	defer cancel()
	done := make([]chan struct{}, n)
	for i := range done {
		done[i] = make(chan struct{})
	}
	var fb failBox
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer wg.Done()
			defer close(done[i])
			for _, d := range b.deps[i] {
				select {
				case <-done[d]:
				case <-ctx.Done():
					return
				}
			}
			if fb.get() != nil {
				return
			}
			cc := &ectx{rs: c.rs, ctx: ctx, path: &path{up: c.path, seg: b.binds[i].key},
				owners: withOwner(c.owners, owner{ph, i})}
			if hf := guard(func() { fr.vals[b.nparams+i] = cc.eval(b.binds[i].x, fr) }); hf != nil {
				fb.set(hf)
				cancel()
			}
		}(i)
	}
	wg.Wait()
	if hf := fb.get(); hf != nil {
		panic(hf)
	}
	if err := c.ctx.Err(); err != nil {
		c.fail("执行已取消：%v", err)
	}
}

func (c *ectx) parallel(n int, fn func(cc *ectx, i int)) {
	ctx, cancel := context.WithCancel(c.ctx)
	defer cancel()
	var fb failBox
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer wg.Done()
			cc := *c
			cc.ctx = ctx
			if hf := guard(func() { fn(&cc, i) }); hf != nil {
				fb.set(hf)
				cancel()
			}
		}(i)
	}
	wg.Wait()
	if hf := fb.get(); hf != nil {
		panic(hf)
	}
}

func (c *ectx) dispatch(v Value, tail bool) (Value, *tailCall) {
	t, ok := v.(*Table)
	if !ok {
		return c.fail("(! …) 需要请求表或批次表，得到 %s", typeName(v)), nil
	}
	if len(t.seq) == 0 {
		if len(t.named) == 0 {
			return t, nil // (! []) 什么也不做
		}
		return c.batch(t), nil
	}
	switch h := t.seq[0].(type) {
	case Symbol:
		return c.request(string(h), t.seq[1:], t.named), nil
	case *Func:
		if !h.IsProc() {
			return c.fail("请求头必须是操作 symbol 或 proc，%s 是 func", h), nil
		}
		if tail {
			return nil, &tailCall{h, t.seq[1:], t.named}
		}
		return c.invoke(h, t.seq[1:], t.named), nil
	case *Table:
		return c.batch(t), nil
	}
	return c.fail("请求头必须是操作 symbol 或 proc，批次的头必须是表；得到 %s", typeName(t.seq[0])), nil
}

func (c *ectx) checkRequestable(name string) *Op {
	op := lookupOp(name)
	if op == nil {
		c.fail("未注册的宿主操作 %s", name)
	}
	ns, _, _ := strings.Cut(name, "/")
	if !c.rs.mod.imports[ns] {
		c.fail("命名空间 %s 没有在 import: 中声明，不能请求 %s", ns, name)
	}
	if !c.rs.granted(name) {
		c.fail("操作 %s 未授权", name)
	}
	return op
}

func callHost(ctx context.Context, op *Op, a *Table) (res any, pv any, err error) {
	defer func() {
		if r := recover(); r != nil {
			pv = r
		}
	}()
	res, err = op.fn(ctx, a)
	return
}

func (c *ectx) request(name string, args []Value, named map[string]Value) Value {
	op := c.checkRequestable(name)
	at := c.path.String()
	write := op.effect == Write
	if write {
		for _, o := range c.owners {
			o.ph.noteWrite(c, o.idx)
		}
	}
	if err := c.ctx.Err(); err != nil {
		if write {
			c.rs.recordWrite(name, at, StatusNotStarted, "执行已取消")
		}
		c.fail("执行已取消，%s 没有发出", name)
	}
	res, pv, err := callHost(c.ctx, op, c.table(args, named))
	if pv != nil {
		// v0.3.1：Halt 是正常中止，不是崩溃
		if h, ok := pv.(Halt); ok {
			c.rs.recordOp(name, at, op.effect, true)
			if write {
				c.rs.recordWrite(name, at, StatusDone, "")
			}
			panic(&hazFail{At: at, Msg: fmt.Sprintf("%s：程序请求以 %d 退出", name, h.Code), halt: &h})
		}
		c.rs.recordOp(name, at, op.effect, false)
		if write {
			c.rs.recordWrite(name, at, StatusUnknown, fmt.Sprint(pv))
		}
		c.fail("宿主操作 %s 崩溃（panic）：%v", name, pv)
	}
	if err != nil {
		c.rs.recordOp(name, at, op.effect, false)
		f := map[string]Value{"ok": false, "error": err.Error()}
		if write {
			stage := StatusUnknown
			if isNotStarted(err) {
				stage = StatusNotStarted
			}
			c.rs.recordWrite(name, at, stage, err.Error())
			f["stage"] = Symbol(stage)
		}
		return c.table(nil, f)
	}
	c.rs.recordOp(name, at, op.effect, true)
	if write {
		c.rs.recordWrite(name, at, StatusDone, "")
	}
	v, cerr := FromGo(res)
	if cerr != nil {
		c.fail("宿主操作 %s 返回了无效的值：%v", name, cerr)
	}
	f := map[string]Value{"ok": true, "value": v}
	if write {
		f["stage"] = Symbol(StatusDone)
	}
	return c.table(nil, f)
}

type batchEntry struct {
	label string
	name  string
	op    *Op
	proc  *Func
	args  []Value
	named map[string]Value
}

// batch：先整体校验（含授权），再执行。命名项只能是读，先于序列执行；
// 序列中连续的读组成一组（都声明 Parallel 时并发），每个写或 proc 是屏障。
func (c *ectx) batch(t *Table) Value {
	parse := func(v Value, label string) batchEntry {
		et, ok := v.(*Table)
		if !ok || len(et.seq) == 0 {
			c.fail("批次项 %s 必须是非空的请求表", label)
		}
		e := batchEntry{label: label, args: et.seq[1:], named: et.named}
		switch h := et.seq[0].(type) {
		case Symbol:
			e.name = string(h)
			e.op = c.checkRequestable(e.name)
		case *Func:
			if !h.IsProc() {
				c.fail("批次项 %s 的头是 func；只能是操作 symbol 或 proc", label)
			}
			e.proc = h
		default:
			c.fail("批次项 %s 的头必须是操作 symbol 或 proc（批次不能嵌套）", label)
		}
		return e
	}
	keys := t.Keys()
	named := make([]batchEntry, len(keys))
	for i, k := range keys {
		e := parse(t.named[k], k)
		if e.op == nil || e.op.effect != Read {
			c.fail("批次的命名项 %s 只能是读操作", k)
		}
		named[i] = e
	}
	seq := make([]batchEntry, len(t.seq))
	for i, v := range t.seq {
		seq[i] = parse(v, "#"+strconv.Itoa(i))
	}

	exec := func(cc *ectx, e batchEntry) Value {
		if e.proc != nil {
			v := cc.invoke(e.proc, e.args, e.named)
			if v == nil {
				cc.fail("批次项 %s 的 proc 返回了 nil；批次结果不能含 nil", e.label)
			}
			return v
		}
		return cc.request(e.name, e.args, e.named)
	}
	runGroup := func(es []batchEntry, out []Value) {
		par := len(es) > 1
		for _, e := range es {
			if e.op == nil || !e.op.parallel {
				par = false
			}
		}
		if !par {
			for i, e := range es {
				out[i] = exec(c.at(e.label), e)
			}
			return
		}
		c.parallel(len(es), func(cc *ectx, i int) { out[i] = exec(cc.at(es[i].label), es[i]) })
	}

	nv := make([]Value, len(named))
	runGroup(named, nv)
	sv := make([]Value, len(seq))
	for i := 0; i < len(seq); {
		j := i
		for j < len(seq) && seq[j].op != nil && seq[j].op.effect == Read {
			j++
		}
		if j > i {
			runGroup(seq[i:j], sv[i:j])
			i = j
			continue
		}
		sv[i] = exec(c.at(seq[i].label), seq[i])
		i++
	}
	nm := make(map[string]Value, len(keys))
	for i, k := range keys {
		nm[k] = nv[i]
	}
	return c.table(sv, nm)
}

// ───────────────────────── 7. Run 与执行记录 ─────────────────────────

type Options struct {
	// Grant 列出授权的操作："db/save"（精确）、"db/*"（整个命名空间）、"*"（全部）。
	Grant []string
	Ctx   context.Context
}

// Result 是一次执行的记录（§8）。
type Result struct {
	OK     bool
	Value  Value
	Err    error
	At     string // 失败发生处的结构路径
	Halt   *Halt  // v0.3.1：非 nil 表示程序通过 Halt 请求退出（此时 OK 为 false）
	Writes []WriteRecord
	Ops    []OpRecord
}

// Table 把执行记录转成 Haz 表，便于显示。
func (r *Result) Table() *Table {
	f := map[string]Value{"ok": r.OK}
	if r.OK {
		f["value"] = r.Value
	} else if r.Err != nil {
		msg := r.Err.Error()
		if hf, ok := r.Err.(*hazFail); ok {
			msg = hf.Msg
		}
		f["error"] = msg
		if r.At != "" {
			f["at"] = r.At
		}
	}
	var ws []Value
	for _, w := range r.Writes {
		wf := map[string]Value{"op": Symbol(w.Op), "at": w.At, "status": Symbol(w.Status)}
		if w.Error != "" {
			wf["error"] = w.Error
		}
		wt, _ := NewTable(nil, wf)
		ws = append(ws, wt)
	}
	if len(ws) > 0 {
		wt, _ := NewTable(ws, nil)
		f["writes"] = wt
	}
	t, _ := NewTable(nil, f)
	return t
}

// Run 执行模块中的 entry（func 或 proc）。
// 执行前会检查：模块中字面可见的每个操作都必须被 Grant 覆盖。
func (m *Module) Run(entry string, opt Options, args ...any) *Result {
	ctx := opt.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	rs := &runState{mod: m, grants: opt.Grant}
	r := &Result{}
	finish := func() *Result {
		rs.mu.Lock()
		r.Writes = append([]WriteRecord(nil), rs.writes...)
		r.Ops = append([]OpRecord(nil), rs.ops...)
		rs.mu.Unlock()
		return r
	}
	failNow := func(msg string) *Result {
		r.Err = &hazFail{Msg: msg}
		return finish()
	}
	i, ok := m.frame.body.names[entry]
	if !ok {
		return failNow("模块中没有 " + entry)
	}
	f, ok := m.frame.vals[i].(*Func)
	if !ok {
		return failNow(entry + " 不是 func 或 proc")
	}
	var hargs []Value
	for k, a := range args {
		v, err := FromGo(a)
		if err != nil {
			return failNow(fmt.Sprintf("第 %d 个参数：%v", k+1, err))
		}
		hargs = append(hargs, v)
	}
	for _, op := range m.ops {
		if !rs.granted(op) {
			return failNow(fmt.Sprintf("执行前检查：操作 %s 未授权（Grant 中没有覆盖它）", op))
		}
	}
	c := &ectx{rs: rs, ctx: ctx}
	var v Value
	if hf := guard(func() { v = c.invoke(f, hargs, nil) }); hf != nil {
		r.Err, r.At, r.Halt = hf, hf.At, hf.halt // v0.3.1：带出 Halt
		return finish()
	}
	r.OK, r.Value = true, v
	return finish()
}

// ───────────────────────── 8. 内置函数 ─────────────────────────

var (
	globals   map[string]Value
	coreTable *Table
)

type bfn = func(c *ectx, a []Value) Value

func init() {
	core := map[string]Value{}
	def := func(name string, fn bfn) {
		full := "core." + name
		core[name] = &Func{name: full, builtin: func(c *ectx, a []Value, named map[string]Value) (Value, *tailCall) {
			if len(named) > 0 {
				c.fail("%s 不接受命名参数", full)
			}
			return fn(c, a), nil
		}}
	}
	defTail := func(name string, fn func(c *ectx, a []Value) *tailCall) {
		full := "core." + name
		core[name] = &Func{name: full, builtin: func(c *ectx, a []Value, named map[string]Value) (Value, *tailCall) {
			if len(named) > 0 {
				c.fail("%s 不接受命名参数", full)
			}
			return nil, fn(c, a)
		}}
	}

	def("len", func(c *ectx, a []Value) Value {
		c.arity("core.len", a, 1)
		switch x := a[0].(type) {
		case *Table:
			return int64(len(x.seq))
		case string:
			return int64(utf8.RuneCountInString(x)) // 按 Unicode 字符计数
		}
		return c.fail("core.len 需要 table 或 string，得到 %s", typeName(a[0]))
	})
	def("type", func(c *ectx, a []Value) Value {
		c.arity("core.type", a, 1)
		return Symbol(typeName(a[0]))
	})
	def("not", func(c *ectx, a []Value) Value {
		c.arity("core.not", a, 1)
		b, ok := a[0].(bool)
		if !ok {
			return c.fail("core.not 需要 bool，得到 %s", typeName(a[0]))
		}
		return !b
	})
	def("get", func(c *ectx, a []Value) Value {
		c.arity("core.get", a, 2)
		t, ok := a[0].(*Table)
		if !ok {
			return c.fail("core.get 的第一个参数必须是 table")
		}
		switch k := a[1].(type) {
		case Symbol:
			return t.named[string(k)]
		case int64:
			if k < 0 || k >= int64(len(t.seq)) {
				return nil
			}
			return t.seq[k]
		}
		return c.fail("core.get 的键必须是 symbol 或整数")
	})
	def("put", func(c *ectx, a []Value) Value {
		c.arity("core.put", a, 3)
		t, ok := a[0].(*Table)
		if !ok {
			return c.fail("core.put 的第一个参数必须是 table")
		}
		seq := append([]Value(nil), t.seq...)
		named := make(map[string]Value, len(t.named)+1)
		for k, v := range t.named {
			named[k] = v
		}
		switch k := a[1].(type) {
		case Symbol:
			if a[2] == nil {
				delete(named, string(k))
			} else {
				named[string(k)] = a[2]
			}
		case int64:
			if a[2] == nil {
				return c.fail("序列中不能放 nil")
			}
			switch {
			case k == int64(len(seq)):
				seq = append(seq, a[2])
			case k >= 0 && k < int64(len(seq)):
				seq[k] = a[2]
			default:
				return c.fail("core.put 的下标 %d 越界（序列长度 %d）", k, len(seq))
			}
		default:
			return c.fail("core.put 的键必须是 symbol 或整数")
		}
		return c.table(seq, named)
	})

	eq := func(c *ectx, a []Value) Value {
		for i := 1; i < len(a); i++ {
			if !Equal(a[0], a[i]) {
				return false
			}
		}
		return true
	}
	def("eq", eq)
	def("=", eq)

	for _, cm := range []struct {
		name, alias string
		ok          func(int) bool
	}{
		{"lt", "<", func(x int) bool { return x < 0 }},
		{"gt", ">", func(x int) bool { return x > 0 }},
		{"le", "<=", func(x int) bool { return x <= 0 }},
		{"ge", ">=", func(x int) bool { return x >= 0 }},
	} {
		cm := cm
		f := func(c *ectx, a []Value) Value {
			c.arity("core."+cm.name, a, 2)
			return cm.ok(numCmp(c, "core."+cm.name, a[0], a[1]))
		}
		def(cm.name, f)
		def(cm.alias, f)
	}

	for _, op := range []byte{'+', '-', '*', '/'} {
		op := op
		def(string(op), func(c *ectx, a []Value) Value { return arith(c, op, a) })
	}

	ints := func(c *ectx, name string, a []Value) (int64, int64) {
		c.arity(name, a, 2)
		x, ok1 := a[0].(int64)
		y, ok2 := a[1].(int64)
		if !ok1 || !ok2 {
			c.fail("%s 需要两个整数", name)
		}
		if y == 0 {
			c.fail("%s：除数为零", name)
		}
		return x, y
	}
	def("quot", func(c *ectx, a []Value) Value {
		x, y := ints(c, "core.quot", a)
		if x == math.MinInt64 && y == -1 {
			return c.fail("core.quot：整数溢出")
		}
		return x / y
	})
	def("rem", func(c *ectx, a []Value) Value {
		x, y := ints(c, "core.rem", a)
		if y == -1 {
			return int64(0)
		}
		return x % y
	})

	def("map", func(c *ectx, a []Value) Value {
		c.arity("core.map", a, 2)
		t, ok := a[0].(*Table)
		if !ok {
			return c.fail("core.map 的第一个参数必须是 table")
		}
		f := c.callable("core.map", a[1])
		out := make([]Value, len(t.seq))
		for i, x := range t.seq {
			v := c.at("#"+strconv.Itoa(i)).invoke(f, []Value{x}, nil)
			if v == nil {
				return c.fail("core.map 的函数对第 %d 项返回了 nil", i)
			}
			out[i] = v
		}
		return c.table(out, nil)
	})
	def("reduce", func(c *ectx, a []Value) Value {
		c.arity("core.reduce", a, 3)
		t, ok := a[0].(*Table)
		if !ok {
			return c.fail("core.reduce 的第一个参数必须是 table")
		}
		f := c.callable("core.reduce", a[2])
		acc := a[1]
		for i, x := range t.seq {
			acc = c.at("#"+strconv.Itoa(i)).invoke(f, []Value{acc, x}, nil)
		}
		return acc
	})

	// core.if 与 core.run 是普通 func：返回尾调用，由 invoke 循环执行被选中的块。
	defTail("if", func(c *ectx, a []Value) *tailCall {
		c.arity("core.if", a, 3)
		cond, ok := a[0].(bool)
		if !ok {
			c.fail("core.if 的条件必须是 bool，得到 %s", typeName(a[0]))
		}
		br := a[2]
		if cond {
			br = a[1]
		}
		return &tailCall{f: c.callable("core.if 的分支", br)}
	})
	defTail("run", func(c *ectx, a []Value) *tailCall {
		c.arity("core.run", a, 1)
		return &tailCall{f: c.callable("core.run", a[0])}
	})

	coreTable = &Table{named: core}
	globals = map[string]Value{"core": coreTable}
	for _, op := range []string{"+", "-", "*", "/", "=", "<", ">", "<=", ">="} {
		globals[op] = core[op]
	}
}

func numCmp(c *ectx, name string, x, y Value) int {
	switch a := x.(type) {
	case int64:
		switch b := y.(type) {
		case int64:
			return cmp.Compare(a, b)
		case float64:
			return -cmpFloatInt(b, a)
		}
	case float64:
		switch b := y.(type) {
		case float64:
			return cmp.Compare(a, b)
		case int64:
			return cmpFloatInt(a, b)
		}
	}
	c.fail("%s 需要两个数字，得到 %s 和 %s", name, typeName(x), typeName(y))
	return 0
}

// cmpFloatInt 精确比较 float64 与 int64（不经有损转换）。
func cmpFloatInt(f float64, i int64) int {
	if f >= two63 {
		return 1
	}
	if f < -two63 {
		return -1
	}
	fl := math.Floor(f)
	fi := int64(fl)
	switch {
	case fi < i:
		return -1
	case fi > i:
		return 1
	case f > fl:
		return 1
	}
	return 0
}

func arith(c *ectx, op byte, a []Value) Value {
	name := "core." + string(op)
	for i, x := range a {
		switch x.(type) {
		case int64, float64:
		default:
			return c.fail("%s 的第 %d 个参数不是数字：%s", name, i+1, Show(x))
		}
	}
	switch len(a) {
	case 0:
		switch op {
		case '+':
			return int64(0)
		case '*':
			return int64(1)
		}
		return c.fail("%s 至少需要一个参数", name)
	case 1:
		switch op {
		case '-':
			return arith2(c, name, '-', int64(0), a[0])
		case '/':
			return arith2(c, name, '/', int64(1), a[0])
		}
		return a[0]
	}
	acc := a[0]
	for _, b := range a[1:] {
		acc = arith2(c, name, op, acc, b)
	}
	return acc
}

func arith2(c *ectx, name string, op byte, x, y Value) Value {
	xi, xInt := x.(int64)
	yi, yInt := y.(int64)
	if xInt && yInt {
		switch op {
		case '+':
			if (yi > 0 && xi > math.MaxInt64-yi) || (yi < 0 && xi < math.MinInt64-yi) {
				return c.fail("%s：整数溢出", name)
			}
			return xi + yi
		case '-':
			if (yi < 0 && xi > math.MaxInt64+yi) || (yi > 0 && xi < math.MinInt64+yi) {
				return c.fail("%s：整数溢出", name)
			}
			return xi - yi
		case '*':
			if xi == 0 || yi == 0 {
				return int64(0)
			}
			r := xi * yi
			if (xi == -1 && yi == math.MinInt64) || (yi == -1 && xi == math.MinInt64) || r/yi != xi {
				return c.fail("%s：整数溢出", name)
			}
			return r
		case '/':
			if yi == 0 {
				return c.fail("%s：除数为零", name)
			}
			if xi == math.MinInt64 && yi == -1 {
				return c.fail("%s：整数溢出", name)
			}
			if xi%yi == 0 {
				return xi / yi
			}
		}
	}
	xf := toFloat(c, name, x)
	yf := toFloat(c, name, y)
	var r float64
	switch op {
	case '+':
		r = xf + yf
	case '-':
		r = xf - yf
	case '*':
		r = xf * yf
	case '/':
		if yf == 0 {
			return c.fail("%s：除数为零", name)
		}
		r = xf / yf
	}
	v, err := normNum(r)
	if err != nil {
		return c.fail("%s：结果不是有限数", name)
	}
	return v
}

func toFloat(c *ectx, name string, v Value) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int64:
		if x > 1<<53 || x < -(1<<53) {
			c.fail("%s：整数 %d 转成浮点数会丢失精度", name, x)
		}
		return float64(x)
	}
	c.fail("%s 需要数字", name)
	return 0
}
