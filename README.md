# Haz

Haz 是一门小型的、以"请求"为中心的脚本语言。
程序本身不会直接产生副作用：所有对外操作都要写成请求 `(! [...])`，交给宿主（Go 程序）去执行。
这套解释器会在加载时尽量把错误查出来，执行时按依赖关系并发运行，并为每一次写操作留下记录。

- 解释器：`internal/haz/haz.go`
- 命令行：`cmd/haz`
- 示例：`examples/`

需要 Go 1.21 或更高版本（代码用到了标准库 `cmp`）。

---

## 快速开始

```sh
go build ./cmd/haz
./haz run examples/cat.haz
./haz run -trace examples/cat.haz   # 同时输出执行记录
```

退出码：

| 退出码 | 含义 |
|---|---|
| 0 | 正常结束 |
| 1 | 执行失败（加载错误、运行时错误、宿主操作崩溃等） |
| n | 程序通过 `sys/exit` 请求以 n 退出（例如 `examples/cat.haz` 的预期退出码是 2） |

---

## 在 Go 中嵌入

使用顺序固定：**先注册，再加载，最后运行。**

```go
import "yourmodule/internal/haz"

// 1. 注册宿主操作（必须在 Load 之前）
haz.Register("db/get", haz.Read, func(ctx context.Context, args *haz.Table) (any, error) {
    id := args.At(0)
    return lookup(id), nil
}).Parallel() // 可选：声明这个读操作可以在批次里与其他并行读同时执行

haz.Register("db/save", haz.Write, func(ctx context.Context, args *haz.Table) (any, error) {
    if !connected() {
        return nil, haz.NotStarted(errors.New("数据库未连接")) // 确定没有生效
    }
    return nil, save(args.At(0))                             // 其他错误一律视为"可能已生效"
})

// 2. 加载：所有静态检查都在这里完成，错误信息带行号
m, err := haz.Load(src)
if err != nil {
    log.Fatal(err)
}

// 3. 运行
r := m.Run("main", haz.Options{
    Grant: []string{"db/*"},
    Ctx:   ctx, // 可选，用于取消
}, "alice")

if r.Halt != nil {
    os.Exit(r.Halt.Code)
}
if !r.OK {
    log.Printf("失败于 %s：%v", r.At, r.Err)
}
fmt.Println(haz.Show(r.Table()))
```

### 宿主 API 一览

| API | 说明 |
|---|---|
| `Register(name, effect, fn) *Op` | 注册操作。`name` 必须形如 `命名空间/操作`，`effect` 为 `haz.Read` 或 `haz.Write` |
| `(*Op).Parallel()` | 声明这个读操作可以在批次中并行执行 |
| `Load(src) (*Module, error)` | 解析并检查模块 |
| `(*Module).Run(entry, Options, args...) *Result` | 执行入口 func 或 proc |
| `(*Module).Imports()` | 返回 `import:` 中声明的命名空间 |
| `NotStarted(err)` | 包装宿主错误，表示这次写操作确定没有生效 |
| `Halt{Code: n}` | 宿主操作中执行 `panic(haz.Halt{Code: n})`，请求程序立即正常退出 |
| `FromGo(x)` | 把 Go 值转换为 Haz 值，同时做校验 |
| `NewTable(seq, named)` | 构造表。序列不能含 nil；值为 nil 的命名项会被省略 |
| `NewList(items...)` | 构造只有序列的表；遇到无效值会 panic |
| `ParseValue(src)` | 把一段静态字面量解析成值 |
| `Show(v)` / `Equal(a, b)` | 文本形式 / 结构相等 |

`FromGo` 支持以下类型：`nil`、`bool`、各种整数（超出 int64 范围会报错）、`float32`/`float64`、`string`（必须是合法 UTF-8）、`[]any`、`[]string`、`map[string]any`、`haz.Symbol`、`*haz.Table`、`*haz.Handle`。需要交给程序但不允许它查看内部的宿主对象，用 `&haz.Handle{V: x}` 包起来。

### 授权

`Options.Grant` 有三种写法：

- `"db/save"`：只授权这一个操作
- `"db/*"`：授权整个命名空间
- `"*"`：授权全部

授权检查分两次进行：

1. **执行前**：模块中字面上出现的每个操作都必须在授权范围内，否则直接失败，一个操作都不会执行。
2. **请求时**：动态构造出来的请求，在发出前再检查一次。

此外，操作所属的命名空间必须在 `import:` 中声明过，并且操作本身必须已经注册。

---

## 语言速览

```haz
; 分号开始注释
import: ['db 'sys]

limit: 10                          ; 模块项只能是静态数据或 func/proc 定义

double: (func [x] (* x 2))         ; func：纯计算，体内恰好一个结果

main: (proc [name]
  user: (! ['db/get name])         ; 命名项：按依赖关系并发求值
  saved: (! ['db/save user.value])
  (core.if saved.ok {'ok} {'failed}))   ; 最后一个位置项就是结果
```

### 值

| 类型 | 写法 | 说明 |
|---|---|---|
| nil | `nil` | 不能出现在序列中 |
| bool | `true` `false` | |
| number | `42` `-3` `1.5` `2e3` | int64 或非整数的 float64。整数值的浮点数会自动规范为整数；不允许 NaN 和 Inf |
| string | `"文本\n"` | UTF-8，转义规则同 Go；不能跨行，换行请用 `\n` |
| symbol | `'name` | |
| table | `[1 2 key: "v"]` | 不可变；由一段序列和一组命名项组成 |
| func / proc | `(func [...] ...)` `(proc [...] ...)` | |
| handle | — | 由宿主提供，不透明 |

相等比较是结构相等。func、proc、handle 按身份比较。

### 名字与路径

- 名字里不能包含 `. : ' /`，不能是保留字（`nil true false func proc !`），也不能看起来像数字。
- `a.b.0` 是路径访问：段是数字就按下标取序列，否则按键取命名项。中途遇到非表时结果为 `nil`。
- 标识符里出现全角标点或中文引号（`：（）［］｛｝；，“”‘’`）会报加载错误，提示改用半角。全角空格按普通空白处理。

### func、proc 与块

```haz
(func [x y scale: 1]   ; 位置参数在前，命名参数写成 名字: 默认值（默认值必须是静态数据）
  s: (+ x y)           ; 命名项
  (* s scale))         ; 恰好一个位置项 = 结果

{ (+ 1 2) }            ; 块：无参 func，恰好一个位置项
```

- **func** 是纯计算，体内不能出现 `(! …)`。
- **proc** 可以发请求。它的非末位位置项必须是 `(! …)`，按顺序执行；最后一个位置项是结果。proc 不能直接调用，只能通过请求调用：`(! [save-user u])`。
- **命名项**之间可以互相引用，但不能形成循环。proc 中的命名项按依赖图并发求值，其中任何一个失败，其余的都会被取消，整个执行中止。
- 位置参数不能为 nil。命名参数传 nil 时取默认值。
- 命名项可以引用自己，但仅限其表达式本身是 func 或 proc 的情况（用于局部递归）。
- 尾位置的调用不会加深栈，可以放心写递归循环。

### 请求 `(! …)`

`(! …)` 只能作为 proc 中命名项或位置项的**最外层表达式**。

```haz
r: (! ['db/get 1])                 ; 单个请求
(! [save-user u])                  ; 调用 proc
(! [['db/get 1] ['db/get 2]])      ; 批次（序列）
(! [a: ['db/get 1] b: ['db/get 2]]) ; 批次（命名项）
(! [])                             ; 什么也不做
```

宿主操作的返回结果是一张表：

| 情况 | 结果 |
|---|---|
| 读成功 | `[ok: true value: …]` |
| 写成功 | `[ok: true value: … stage: 'done]` |
| 读失败 | `[ok: false error: "…"]` |
| 写失败 | `[ok: false error: "…" stage: 'unknown]`；如果宿主用 `NotStarted` 包装了错误，则为 `stage: 'not-started` |

宿主返回 error 时**不会**中止程序，失败信息会以 `ok: false` 交给程序自己处理。宿主操作 panic 时，整个执行中止，这次写操作记为 `unknown`。

### 批次

1. 执行前先对整个批次做校验，包括授权检查。批次不能嵌套，每一项的头必须是操作 symbol 或 proc。
2. 命名项只能是读操作，并且先于序列执行。
3. 序列中连续的读操作组成一组，组内操作都声明了 `Parallel()` 时并发执行，否则按顺序执行。
4. 每个写操作和每个 proc 都是屏障，前面的执行完才会继续往下走。
5. 批次项中的 proc 不能返回 nil。

### 静态规则

| 规则 | 内容 |
|---|---|
| R4 | proc 中两个包含写操作的命名项之间，必须存在确定的先后关系（一个直接或间接引用另一个）。能静态判断的在加载时检查，其余的在运行时检查。调用 proc 一律按写操作处理 |
| R5 | 每个命名项都必须被使用 |

另外，加载时还会检查：名字是否已定义、宿主操作名是否已注册、命名空间是否已在 `import:` 中声明，以及 `(! …)` 的位置是否合法。

### import

```haz
import: ['fs 'io]
```

位置项用来声明效应命名空间。命名项形式（`name: "path.haz"` 或 `name: 'std/…`）是为多文件模块预留的，**目前尚未实现**，写了会报加载错误。

---

## 内置函数

全部位于 `core` 表中。其中 `+ - * / = < > <= >=` 也可以不带前缀直接使用。

| 函数 | 说明 |
|---|---|
| `core.len` | 表的序列长度，或字符串的字符数（按 Unicode 字符计数） |
| `core.type` | 返回类型 symbol：`'nil 'bool 'number 'string 'symbol 'table 'func 'proc 'handle` |
| `core.not` | 布尔取反 |
| `core.get t k` | `k` 为 symbol 时取命名项，为整数时取序列项；取不到返回 nil |
| `core.put t k v` | 返回一张新表。命名项传 nil 表示删除；下标等于长度时追加；序列中不能放 nil |
| `core.eq` / `=` | 结构相等，可以接受多个参数 |
| `lt gt le ge` / `< > <= >=` | 数字比较，整数与浮点数之间也能精确比较 |
| `+ - * /` | 有溢出检查。整数能整除时 `/` 返回整数，否则返回浮点数；绝对值超过 2^53 的整数参与浮点运算会报错 |
| `core.quot` / `core.rem` | 整数商 / 整数余数 |
| `core.map t f` | 对序列逐项调用 f，f 不能返回 nil |
| `core.reduce t init f` | 左折叠 |
| `core.if c 块1 块2` | 条件必须是 bool，被选中的分支以尾调用方式执行 |
| `core.run 块` | 执行一个块 |

内置函数不接受命名参数。

---

## 执行记录

`Run` 返回 `*Result`：

```go
type Result struct {
    OK     bool
    Value  Value
    Err    error
    At     string        // 失败发生处的结构路径，例如 main/user/#0
    Halt   *Halt         // 非 nil 表示程序请求退出（此时 OK 为 false）
    Writes []WriteRecord // 每次写操作：Op、At、Status、Error
    Ops    []OpRecord    // 每次宿主操作：Op、At、Effect、OK
}
```

写操作有三种状态：

| 状态 | 含义 |
|---|---|
| `done` | 已完成 |
| `not-started` | 确定没有生效（被取消，或宿主返回了 `NotStarted` 包装的错误） |
| `unknown` | 可能已经生效（宿主返回了普通错误，或者 panic） |

`r.Table()` 会把执行记录转成 Haz 表，方便显示。

---

## 程序退出（Halt）

宿主操作执行 `panic(haz.Halt{Code: n})` 后：

- 这次操作记为成功，如果它是写操作，状态记为 `done`；
- 整个执行立即中止，`Result.OK` 为 false，`Result.Halt.Code == n`。

命令行工具里的 `sys/exit` 就是这样实现的。

**已知的边界情况：** 如果 Halt 和另一个失败在同一个 proc 中并发发生，`Result` 只记录先发生的那一个。失败先发生时，`Result.Halt` 为 nil，退出码是 1。这和"第一个失败获胜"的规则一致。
