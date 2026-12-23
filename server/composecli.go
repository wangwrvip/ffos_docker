package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// composeAvailableTimeout 是探测 `docker compose version` 的最长等待时间。
	composeAvailableTimeout = 5 * time.Second
	// composeWaitDelay 是子进程退出后等待其输出管道关闭的最长时间；
	// 防止被终止进程的子进程继续持有管道导致 Wait 永久阻塞。
	composeWaitDelay = 2 * time.Second
)

// ComposeResult 是一次 Compose CLI 命令的执行结果。
// 即使 exitCode 非零也作为正常结果返回，由前端展示 stdout/stderr。
type ComposeResult struct {
	// ExitCode 是进程退出码；被信号终止时为 -1。
	ExitCode int `json:"exitCode"`
	// Stdout 是标准输出文本。
	Stdout string `json:"stdout"`
	// Stderr 是标准错误文本。
	Stderr string `json:"stderr"`
}

// ComposeRunner 抽象 Compose CLI 的可用性探测、一次性命令与日志流。
// 生产环境使用 ComposeCLI；测试可注入假实现。
type ComposeRunner interface {
	// Available 探测宿主机 `docker compose` 是否可用；不可用时返回非 nil 错误。
	Available(ctx context.Context) error
	// Run 在 projectDir 执行一次 Compose 命令并返回退出结果；
	// 非零退出码通过 ComposeResult.ExitCode 表达且 error 为 nil，启动/超时等失败返回 error。
	Run(ctx context.Context, projectDir string, args ...string) (ComposeResult, error)
	// StreamLogs 在 projectDir 启动 Compose 日志命令，返回合并后的输出流；
	// 调用方关闭返回的 ReadCloser 时应终止子进程并等待其退出。
	StreamLogs(ctx context.Context, projectDir string, args ...string) (io.ReadCloser, error)
}

// ComposeCLI 是 ComposeRunner 的真实实现：通过子进程调用宿主机 `docker compose`。
type ComposeCLI struct {
	// bin 是 docker 可执行文件路径；NewComposeCLI 未找到时为空串，由 Available 报错。
	bin string
}

// NewComposeCLI 查找宿主机 docker 可执行文件并构造 Compose CLI 执行器。
// 未找到 docker 时不返回错误，而是保留空 bin，由 Available/Run/StreamLogs 返回错误。
func NewComposeCLI() *ComposeCLI {
	bin, err := exec.LookPath("docker")
	if err != nil {
		// 保留空串即可：Available 会统一报告 COMPOSE_UNAVAILABLE。
		return &ComposeCLI{bin: ""}
	}
	return &ComposeCLI{bin: bin}
}

// newComposeCommand 构造 `docker compose <args...>` 子进程：
//   - 固定把 "compose" 作为第一个参数，避免调用方拼接任意子命令前缀；
//   - 使用独立进程组（Setpgid），取消时向 -pid 发送 SIGKILL 一并终止子进程；
//   - WaitDelay 避免孙进程持有管道导致 Wait 挂死。
func newComposeCommand(ctx context.Context, bin, dir string, args ...string) *exec.Cmd {
	// append 到新切片，避免修改调用方传入的参数切片。
	fullArgs := append([]string{"compose"}, args...)
	cmd := exec.CommandContext(ctx, bin, fullArgs...)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Cancel 在 ctx 取消时调用：杀整个进程组，确保 docker compose 的子进程也被清理。
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			// 进程已退出时 ESRCH 视为完成，避免 Wait 把取消当作异常错误。
			if errors.Is(err, syscall.ESRCH) {
				return os.ErrProcessDone
			}
			return err
		}
		return nil
	}
	cmd.WaitDelay = composeWaitDelay
	return cmd
}

// Available 实现 ComposeRunner.Available：
// 以 5s 超时执行 `docker compose version`，失败（缺少二进制/无插件/超时）返回错误。
func (c *ComposeCLI) Available(ctx context.Context) error {
	if c == nil || c.bin == "" {
		return errors.New("docker CLI not found")
	}
	// 在调用方上下文基础上再限制 5s；父上下文更早取消时以其为准。
	checkCtx, cancel := context.WithTimeout(ctx, composeAvailableTimeout)
	defer cancel()

	cmd := newComposeCommand(checkCtx, c.bin, "", "version")
	output, err := cmd.CombinedOutput()
	if err != nil {
		if msg := strings.TrimSpace(string(output)); msg != "" {
			return fmt.Errorf("docker compose unavailable: %w: %s", err, msg)
		}
		return fmt.Errorf("docker compose unavailable: %w", err)
	}
	return nil
}

// Run 实现 ComposeRunner.Run：
// 在 projectDir 执行 `docker compose <args...>`，分别捕获 stdout/stderr。
//   - 正常结束（退出码 0）返回 ComposeResult{ExitCode:0,...}, nil；
//   - 非零退出返回 ComposeResult{ExitCode:N,...}, nil（由调用方按 200 返回给前端）；
//   - 上下文取消/超时或进程启动失败返回 error。
func (c *ComposeCLI) Run(ctx context.Context, projectDir string, args ...string) (ComposeResult, error) {
	if c == nil || c.bin == "" {
		return ComposeResult{}, errors.New("docker CLI not found")
	}
	cmd := newComposeCommand(ctx, c.bin, projectDir, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	runErr := cmd.Run()
	result := ComposeResult{
		Stdout: stdout.String(),
		Stderr: stderr.String(),
	}
	if runErr == nil {
		return result, nil
	}
	// 调用方取消或超时（包括 120s 动作超时）属于执行失败，上抛 error 由 handler 返回 502。
	if ctx.Err() != nil {
		return result, fmt.Errorf("run docker compose: %w", ctx.Err())
	}
	// 正常启动后以非零状态退出：退出码作为结果返回，不视为调用错误。
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		result.ExitCode = exitErr.ExitCode()
		return result, nil
	}
	return result, fmt.Errorf("start docker compose: %w", runErr)
}

// composeStreamReader 包装 Compose 日志子进程：读取合并后的输出，Close 时终止进程并等待退出。
type composeStreamReader struct {
	// reader 是命令 stdout/stderr 合并写入的管道读端。
	reader *io.PipeReader
	// cancel 取消子进程上下文，触发 newComposeCommand 的 Cancel 杀进程组。
	cancel context.CancelFunc
	// done 在 cmd.Wait 返回后收到结果（缓冲为 1，不会阻塞等待协程）。
	done <-chan error
	// closeOnce 保证 Close 只执行一次清理并等待进程退出。
	closeOnce sync.Once
	// closeErr 保存首次 Close 时 reader.Close 的错误。
	closeErr error
}

// Read 从合并输出管道读取数据。
func (s *composeStreamReader) Read(p []byte) (int, error) {
	return s.reader.Read(p)
}

// Close 终止日志子进程并等待其退出；可安全重复调用。
func (s *composeStreamReader) Close() error {
	s.closeOnce.Do(func() {
		// 先取消上下文（杀进程组），再关闭读端唤醒可能阻塞的读取方，最后等待 Wait 结束。
		s.cancel()
		s.closeErr = s.reader.Close()
		<-s.done
	})
	return s.closeErr
}

// StreamLogs 实现 ComposeRunner.StreamLogs：
// 启动 `docker compose <args...>`，把 stdout 与 stderr 合并写入同一管道，
// 返回的 ReadCloser 在 Close 时取消上下文、关闭管道并等待子进程退出。
func (c *ComposeCLI) StreamLogs(ctx context.Context, projectDir string, args ...string) (io.ReadCloser, error) {
	if c == nil || c.bin == "" {
		return nil, errors.New("docker CLI not found")
	}
	// 每个日志流拥有可取消上下文，便于 Close 时只终止当前子进程。
	runCtx, cancel := context.WithCancel(ctx)
	cmd := newComposeCommand(runCtx, c.bin, projectDir, args...)

	pipeReader, pipeWriter := io.Pipe()
	// io.PipeWriter 的 Write 可并发调用，os/exec 的两个拷贝协程可安全共享。
	cmd.Stdout = pipeWriter
	cmd.Stderr = pipeWriter

	if err := cmd.Start(); err != nil {
		cancel()
		// 关闭两端，避免调用方或内部协程永久等待。
		_ = pipeWriter.CloseWithError(err)
		_ = pipeReader.Close()
		return nil, fmt.Errorf("start docker compose: %w", err)
	}

	// Wait 必须在后台进行：等进程退出后关闭写端，让读取方收到 EOF 或退出错误。
	done := make(chan error, 1)
	go func() {
		waitErr := cmd.Wait()
		if waitErr != nil {
			// 非零退出或被杀：把错误传给读取方；若调用方已主动关闭读端，该错误会被忽略。
			_ = pipeWriter.CloseWithError(waitErr)
		} else {
			_ = pipeWriter.Close()
		}
		done <- waitErr
	}()

	return &composeStreamReader{
		reader: pipeReader,
		cancel: cancel,
		done:   done,
	}, nil
}
