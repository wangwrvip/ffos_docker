package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"sort"
)

// maxLogLineBytes 是单条日志行的最大字节数（64 KiB）。
// 超过后截断发送并丢弃该行剩余字节，避免缓冲区无限增长或阻塞流。
const maxLogLineBytes = 65536

// streamReadBufferSize 是流式读取时每次读取的缓冲区大小（32 KiB）。
const streamReadBufferSize = 32 * 1024

// lineSplitter 把原始字节流按换行切分为日志行并回调 emit。
// 不同流（stdout/stderr）分别维护未完成行缓冲，保证跨帧时归属正确；
// 每行去掉结尾的 '\r'（兼容 CRLF），超过 maxLogLineBytes 时截断后立即回调。
type lineSplitter struct {
	// emit 接收 (stream, text) 回调；返回错误时停止处理并向上返回。
	emit func(stream, text string) error
	// streams 按流名保存未以换行结束的当前行缓冲。
	streams map[string]*lineBuffer
}

// lineBuffer 是单个流的行缓冲状态。
type lineBuffer struct {
	// buf 保存当前尚未遇到换行的行内容（最多 maxLogLineBytes 字节）。
	buf []byte
	// truncated 表示当前行已因超长截断发送，需丢弃后续字节直到遇到换行。
	truncated bool
}

// newLineSplitter 创建按行切分器。
func newLineSplitter(emit func(stream, text string) error) *lineSplitter {
	return &lineSplitter{
		emit:    emit,
		streams: make(map[string]*lineBuffer),
	}
}

// Feed 向切分器送入某条流的一段数据，遇到完整行时立即回调 emit。
// 单行长度超过 maxLogLineBytes 时先按上限截断回调一次，随后丢弃该行剩余部分。
func (s *lineSplitter) Feed(stream string, data []byte) error {
	if s == nil {
		return nil
	}
	if stream == "" {
		stream = "stdout"
	}
	buf := s.streams[stream]
	if buf == nil {
		buf = &lineBuffer{}
		s.streams[stream] = buf
	}

	for len(data) > 0 {
		// 当前行已经截断发送：丢弃后续字节直到换行，结束该行。
		if buf.truncated {
			idx := bytes.IndexByte(data, '\n')
			if idx < 0 {
				return nil
			}
			buf.truncated = false
			data = data[idx+1:]
			continue
		}

		// 取到下一个换行（或本次全部数据）为止的一段。
		var part []byte
		hasNewline := false
		if idx := bytes.IndexByte(data, '\n'); idx >= 0 {
			part = data[:idx]
			data = data[idx+1:]
			hasNewline = true
		} else {
			part = data
			data = nil
		}

		if len(part) > 0 {
			remaining := maxLogLineBytes - len(buf.buf)
			if len(part) > remaining {
				// 超过单行上限：截到上限后立即发送，并标记丢弃后续。
				buf.buf = append(buf.buf, part[:remaining]...)
				if err := s.emitLine(stream, buf.buf); err != nil {
					return err
				}
				buf.buf = buf.buf[:0]
				buf.truncated = true
			} else {
				buf.buf = append(buf.buf, part...)
			}
		}

		if hasNewline {
			if buf.truncated {
				// 已截断发送的行在换行处结束，不再发送剩余内容。
				buf.truncated = false
			} else {
				if err := s.emitLine(stream, buf.buf); err != nil {
					return err
				}
				buf.buf = buf.buf[:0]
			}
		}
	}
	return nil
}

// Flush 在输入结束时发送各流尚未以换行结尾的残留行。
// 已截断发送的行不再重复输出；输出顺序按流名排序以保证确定性。
func (s *lineSplitter) Flush() error {
	if s == nil {
		return nil
	}
	names := make([]string, 0, len(s.streams))
	for name := range s.streams {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		buf := s.streams[name]
		if buf == nil {
			continue
		}
		if buf.truncated {
			buf.truncated = false
			buf.buf = buf.buf[:0]
			continue
		}
		if len(buf.buf) == 0 {
			continue
		}
		if err := s.emitLine(name, buf.buf); err != nil {
			return err
		}
		buf.buf = buf.buf[:0]
	}
	return nil
}

// emitLine 去掉行尾的 '\r' 后回调 emit。
func (s *lineSplitter) emitLine(stream string, line []byte) error {
	if len(line) > 0 && line[len(line)-1] == '\r' {
		line = line[:len(line)-1]
	}
	if s.emit == nil {
		return nil
	}
	return s.emit(stream, string(line))
}

// demuxDockerStream 读取 Docker 日志/exec 流并按流回调 emit。
//
// tty=true 时 Docker 不添加多路复用头，所有字节都视为 stdout；
// tty=false 时按 Docker 8 字节头解复用：字节 0 为流类型（1=stdout、2=stderr），
// 字节 4–7 为大端 uint32 payload 长度。payload 分块读取，避免为超长帧一次性分配大内存。
// 读到正常 EOF 返回 nil；残缺帧或底层读取失败返回对应错误。
func demuxDockerStream(r io.Reader, tty bool, emit func(stream string, data []byte) error) error {
	if r == nil {
		return nil
	}
	if emit == nil {
		emit = func(string, []byte) error { return nil }
	}

	if tty {
		buf := make([]byte, streamReadBufferSize)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				if emitErr := emit("stdout", buf[:n]); emitErr != nil {
					return emitErr
				}
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					return nil
				}
				return err
			}
		}
	}

	header := make([]byte, 8)
	buf := make([]byte, streamReadBufferSize)
	for {
		// 帧头必须完整读取 8 字节；起点处 EOF 视为干净结束。
		if _, err := io.ReadFull(r, header); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		// Docker 流类型 1=stdout、2=stderr；其余值按 stdout 处理以保持健壮。
		stream := "stdout"
		if header[0] == 2 {
			stream = "stderr"
		}
		remaining := int64(binary.BigEndian.Uint32(header[4:8]))
		for remaining > 0 {
			chunk := int64(len(buf))
			if remaining < chunk {
				chunk = remaining
			}
			n, err := io.ReadFull(r, buf[:int(chunk)])
			if n > 0 {
				if emitErr := emit(stream, buf[:n]); emitErr != nil {
					return emitErr
				}
			}
			remaining -= int64(n)
			if err != nil {
				if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
					return io.ErrUnexpectedEOF
				}
				return err
			}
		}
	}
}
