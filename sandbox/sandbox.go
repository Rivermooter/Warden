// Package sandbox 定义 Warden 调沙箱的接口。
//
// bot 在沙箱外，内嵌工具（run_code、read_file、write_file）都经过这个接口。
// 换沙箱只换实现：Local 用于开发，Docker 和 Instabox 的实现放在后面的阶段。
package sandbox

import (
	"context"
	"time"
)

// ExecRequest 是一次命令执行。Dir 是沙箱里的工作目录，空则用沙箱默认目录。
type ExecRequest struct {
	Command []string
	Dir     string
	Env     []string
	Stdin   []byte
	Timeout time.Duration // 0 表示用实现自己的默认值
}

// ExecResult 是命令的结果。命令本身失败（退出码非 0）不算 error。
type ExecResult struct {
	ExitCode int
	Stdout   []byte
	Stderr   []byte
	TimedOut bool
}

// Sandbox 是一个能执行命令、读写文件的环境。
type Sandbox interface {
	Exec(ctx context.Context, req ExecRequest) (ExecResult, error)
	ReadFile(ctx context.Context, path string) ([]byte, error)
	WriteFile(ctx context.Context, path string, data []byte) error
}
