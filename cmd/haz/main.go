// Command haz 是 Haz 语言的命令行工具。
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"hazdemo/internal/haz"
	"hazdemo/internal/std"
)

const version = "0.3.1"

const usageText = `用法：
  haz run   [-grant 列表] [-entry 入口] [-trace] 程序.haz [参数…]
  haz check 程序.haz…
  haz version

退出码：
  0    正常结束（main 返回非整数值时也是 0）
  n    main 返回整数 n（0～255），或执行了 (! ['sys/exit n])
  1    执行失败，或 main 返回 false、超出 0～255 的整数
  2    用法错误、文件读取失败、加载检查失败
`

func main() { os.Exit(run(os.Args[1:], os.Stderr)) }

func run(args []string, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usageText)
		return 2
	}
	switch args[0] {
	case "run":
		return cmdRun(args[1:], stderr)
	case "check":
		return cmdCheck(args[1:], stderr)
	case "version", "-version", "--version":
		fmt.Println("haz", version)
		return 0
	case "help", "-h", "-help", "--help":
		fmt.Print(usageText)
		return 0
	}
	fmt.Fprintf(stderr, "haz: 未知子命令 %q\n\n%s", args[0], usageText)
	return 2
}

func cmdRun(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("haz run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	grant := fs.String("grant", "", "授权的操作，逗号分隔，如 fs/read,io/*；默认授予 import: 中声明的全部命名空间")
	entry := fs.String("entry", "main", "入口 proc 的名字")
	trace := fs.Bool("trace", false, "结束后把写操作记录打印到标准错误")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() < 1 {
		fmt.Fprintf(stderr, "haz run: 缺少程序文件\n\n%s", usageText)
		return 2
	}
	// 文件名之后的内容全部原样交给程序，即使看起来像选项。
	file, progArgs := fs.Arg(0), fs.Args()[1:]

	std.Install(progArgs)
	m, ok := load(file, stderr)
	if !ok {
		return 2
	}

	// progArgs 以 []string 传入，由 FromGo 转成字符串序列并校验 UTF-8。
	r := m.Run(*entry, haz.Options{Grant: parseGrant(*grant)}, progArgs)

	if *trace {
		for _, w := range r.Writes {
			fmt.Fprintf(stderr, "write %-12s %-12s at %s %s\n", w.Op, w.Status, w.At, w.Error)
		}
	}
	if r.Halt != nil {
		return r.Halt.Code
	}
	if !r.OK {
		fmt.Fprintf(stderr, "haz: 执行失败：%v\n", r.Err) // Err 已带结构路径
		return 1
	}
	return exitCodeOf(r.Value)
}

func cmdCheck(args []string, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintf(stderr, "haz check: 缺少程序文件\n\n%s", usageText)
		return 2
	}
	std.Install(nil)
	bad := 0
	for _, f := range args {
		if _, ok := load(f, stderr); ok {
			fmt.Printf("%s: ok\n", f)
		} else {
			bad++
		}
	}
	if bad > 0 {
		return 2
	}
	return 0
}

func load(file string, stderr io.Writer) (*haz.Module, bool) {
	src, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintf(stderr, "haz: %v\n", err)
		return nil, false
	}
	m, err := haz.Load(string(src))
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", file, err)
		return nil, false
	}
	return m, true
}

// parseGrant：不写 -grant 时授予 "*"。Load 已经保证程序只能使用 import:
// 里声明过的命名空间，所以 "*" 的实际效果就是"授予 import: 声明的全部"。
// 写了 -grant 就只授予列出的部分，只能收紧，不能放宽。
func parseGrant(s string) []string {
	if strings.TrimSpace(s) == "" {
		return []string{"*"}
	}
	var out []string
	for _, g := range strings.Split(s, ",") {
		if g = strings.TrimSpace(g); g != "" {
			out = append(out, g)
		}
	}
	return out
}

// exitCodeOf 根据 main 的返回值决定退出码。
func exitCodeOf(v haz.Value) int {
	switch x := v.(type) {
	case bool:
		if !x {
			return 1
		}
	case int64:
		if x >= 0 && x <= 255 {
			return int(x)
		}
		return 1
	}
	return 0
}
