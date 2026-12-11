// the main haz tester
package haz

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
)

var (
	savedMu sync.Mutex
	saved   []Value
)

func savedLen() int {
	savedMu.Lock()
	defer savedMu.Unlock()
	return len(saved)
}

func init() {
	Register("db/save", Write, func(ctx context.Context, a *Table) (any, error) {
		savedMu.Lock()
		saved = append(saved, a.At(0))
		savedMu.Unlock()
		return a.At(0), nil
	})
	Register("db/get", Read, func(ctx context.Context, a *Table) (any, error) {
		return a.At(0), nil
	}).Parallel()
	Register("db/fail", Write, func(ctx context.Context, a *Table) (any, error) {
		return nil, errors.New("磁盘已满")
	})
	Register("db/refuse", Write, func(ctx context.Context, a *Table) (any, error) {
		return nil, NotStarted(errors.New("连接被拒绝"))
	})
	Register("db/boom", Write, func(ctx context.Context, a *Table) (any, error) {
		panic("宿主炸了")
	})
	Register("db/bad", Read, func(ctx context.Context, a *Table) (any, error) {
		return math.NaN(), nil
	})
}

func run(t *testing.T, src string, args ...any) *Result {
	t.Helper()
	m, err := Load(src)
	if err != nil {
		t.Fatalf("加载失败：%v", err)
	}
	return m.Run("main", Options{Grant: []string{"db/*"}}, args...)
}

func loadErr(t *testing.T, src, want string) {
	t.Helper()
	_, err := Load(src)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("期望加载错误包含 %q，得到 %v", want, err)
	}
}

func TestArith(t *testing.T) {
	r := run(t, "main: (func [] [(/ 7 2) (/ 6 3) (< 1 1.5) (- 5) (core.quot 7 2) (core.rem 7 2)])")
	if !r.OK || Show(r.Value) != "[3.5 2 true -5 3 1]" {
		t.Errorf("算术：%s %v", Show(r.Value), r.Err)
	}
	r = run(t, "main: (func [] (+ 9223372036854775807 1))")
	if r.OK || !strings.Contains(r.Err.Error(), "溢出") {
		t.Errorf("溢出应失败：%v", r.Err)
	}
	r = run(t, `main: (func [] (* "a"))`)
	if r.OK {
		t.Errorf("(* \"a\") 应失败")
	}
}

func TestTailCall(t *testing.T) {
	src := `
loop: (func [n acc]
  (core.if (= n 0)
    {acc}
    {(loop (- n 1) (+ acc n))}))
main: (func [] (loop 1000000 0))`
	r := run(t, src)
	if !r.OK || !Equal(r.Value, int64(500000500000)) {
		t.Errorf("尾调用：%s %v", Show(r.Value), r.Err)
	}
}

func TestProcTailRequest(t *testing.T) {
	src := `import: ['db]
tick: (proc [n]
  (! ['db/save n])
  (! (core.if (= n 0) {[]} {[tick (- n 1)]})))
main: (proc [] (! [tick 3]))`
	r := run(t, src)
	if !r.OK || len(r.Writes) != 4 {
		t.Errorf("proc 尾请求：%v %v", r.Err, r.Writes)
	}
}

func TestLoadErrors(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"未定义名字", "main: (func [] (fo 1))", "未定义"},
		{"未使用命名项", "main: (func [] x: 1 2)", "没有被使用"},
		{"func 里的 !", "import: ['db]\nmain: (func [] (! ['db/get 1]))", "只能作为"},
		{"块里的 !", "import: ['db]\nmain: (proc [] r: (core.run {(! ['db/get 1])}) r)", "只能作为"},
		{"非末位不是 !", "main: (proc [] 1 2)", "非末位"},
		{"循环依赖", "main: (func [] a: b b: a [a b])", "循环"},
		{"未导入", "main: (proc [] (! ['db/save 1]) 'ok)", "import"},
		{"未注册", "import: ['db]\nmain: (proc [] (! ['db/nope 1]) 'ok)", "未注册"},
		{"core 拼写", "main: (func [] (core.lenn [1]))", "core 中没有"},
		{"R4", "import: ['db]\nmain: (proc [] b: (! ['db/save 1]) a: (! ['db/save 2]) [a b])", "没有确定先后"},
		{"全角冒号", "main：(func [] 1)", "全角"},
		{"整数越界", "main: (func [] 9223372036854775808)", "int64"},
		{"直接调用宿主操作", "main: (func [] (db/get 1))", "只能通过请求"},
		{"模块项非静态", "x: (+ 1 2)\nmain: (func [] x)", "静态"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { loadErr(t, tc.src, tc.want) })
	}
}

func TestWriteStatus(t *testing.T) {
	r := run(t, "import: ['db]\nmain: (proc []\n (! ['db/save 1])\n (! ['db/fail 2])\n (! ['db/refuse 3])\n 'ok)")
	if !r.OK {
		t.Fatalf("应成功：%v", r.Err)
	}
	want := []string{StatusDone, StatusUnknown, StatusNotStarted}
	if len(r.Writes) != len(want) {
		t.Fatalf("写记录：%v", r.Writes)
	}
	for i, w := range r.Writes {
		if w.Status != want[i] {
			t.Errorf("第 %d 个写：%s，期望 %s", i, w.Status, want[i])
		}
	}
}

func TestHostPanic(t *testing.T) {
	before := savedLen()
	r := run(t, "import: ['db]\nmain: (proc [] (! ['db/boom 1]) (! ['db/save 2]) 'ok)")
	if r.OK || !strings.Contains(r.Err.Error(), "panic") {
		t.Fatalf("宿主 panic 应中止执行：%v", r.Err)
	}
	if len(r.Writes) != 1 || r.Writes[0].Status != StatusUnknown || savedLen() != before {
		t.Errorf("panic 后不应继续写：%v", r.Writes)
	}
}

func TestHostBadValue(t *testing.T) {
	r := run(t, "import: ['db]\nmain: (proc [] r: (! ['db/bad 1]) r)")
	if r.OK || !strings.Contains(r.Err.Error(), "无效") {
		t.Errorf("NaN 返回值应失败：%v", r.Err)
	}
}

func TestBatch(t *testing.T) {
	r := run(t, "import: ['db]\nmain: (proc [] r: (! [x: ['db/get 1] y: ['db/get 2] ['db/get 3] ['db/save 4] ['db/get 5]]) r)")
	if !r.OK {
		t.Fatalf("批次：%v", r.Err)
	}
	tb := r.Value.(*Table)
	if tb.Len() != 3 || tb.At(1).(*Table).Get("stage") != Symbol(StatusDone) ||
		!Equal(tb.Get("x").(*Table).Get("value"), int64(1)) {
		t.Errorf("批次结果：%s", Show(tb))
	}
}

func TestR4Ordered(t *testing.T) {
	r := run(t, "import: ['db]\nmain: (proc [] a: (! ['db/save 1]) b: (! ['db/save a.value]) [a b])")
	if !r.OK || len(r.Writes) != 2 || r.Writes[0].At != "main/a" {
		t.Errorf("有依赖的写：%v %v", r.Err, r.Writes)
	}
}

func TestR4Runtime(t *testing.T) {
	r := run(t, "import: ['db]\nmain: (proc [] r: ['db/save 1] a: (! r) b: (! r) [a b])")
	if r.OK || !strings.Contains(r.Err.Error(), "R4") {
		t.Errorf("运行时 R4 应失败：%v", r.Err)
	}
}

func TestGrantPrecheck(t *testing.T) {
	m, err := Load("import: ['db]\nmain: (proc [] (! ['db/save 1]) 'ok)")
	if err != nil {
		t.Fatal(err)
	}
	before := savedLen()
	r := m.Run("main", Options{Grant: []string{"db/get"}})
	if r.OK || len(r.Writes) != 0 || savedLen() != before || !strings.Contains(r.Err.Error(), "未授权") {
		t.Errorf("执行前授权检查：%v %v", r.Err, r.Writes)
	}
}

func TestFromGo(t *testing.T) {
	if _, err := FromGo(math.Inf(1)); err == nil {
		t.Error("Inf 应被拒绝")
	}
	if v, err := FromGo(2.0); err != nil || !Equal(v, int64(2)) {
		t.Errorf("2.0 应规范化为整数：%v %v", v, err)
	}
	if _, err := FromGo([]any{1, nil}); err == nil {
		t.Error("序列中的 nil 应被拒绝")
	}
}

func TestParseValue(t *testing.T) {
	v, err := ParseValue(`[1 'a x: "s"]`)
	if err != nil || Show(v) != `[1 'a x: "s"]` {
		t.Errorf("ParseValue：%s %v", Show(v), err)
	}
}

func TestMerged(t *testing.T) {
	if r := run(t, "main: (func [xs] sizes: (core.map xs core.len) (core.reduce sizes 0 +))",
		[]string{"ab", "cde"}); !r.OK || !Equal(r.Value, int64(5)) {
		t.Errorf("core 函数作为值：%s %v", Show(r.Value), r.Err)
	}
	r := run(t, "import: ['db]\nmain: (proc []\n  save: (proc [x] (! ['db/save x]) x)\n  (! [save 1])\n  'ok)")
	if !r.OK || len(r.Writes) != 1 {
		t.Errorf("局部 proc：%v %v", r.Err, r.Writes)
	}
	if r := run(t, "main: (func [] (core.run {42}))"); !r.OK || !Equal(r.Value, int64(42)) {
		t.Errorf("core.run：%s %v", Show(r.Value), r.Err)
	}
	if r := run(t, "main:\u3000(func\u3000[]\u30001)"); !r.OK || !Equal(r.Value, int64(1)) {
		t.Errorf("全角空格：%v", r.Err)
	}
	loadErr(t, "main：(func [] 1)", "全角")
	loadErr(t, "import: ['db]\nmain: (proc [] b: (! ['db/save 1]) a: (! ['db/save 2]) [a b])", "没有确定先后")
}
