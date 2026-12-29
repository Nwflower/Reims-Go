package prociso

import "io"

// stdioCommon holds the platform-independent stdio pipes and process identity
// shared by StdioManagedProcess across Windows and Unix builds.
type stdioCommon struct {
	pid             int
	createTime100ns int64
	stdin           io.WriteCloser
	stdout          io.ReadCloser
	stderr          io.ReadCloser
}

// Stdin returns the parent write end of the child's stdin pipe.
func (p *stdioCommon) Stdin() io.WriteCloser { return p.stdin }

// Stdout returns the parent read end of the child's stdout pipe.
func (p *stdioCommon) Stdout() io.ReadCloser { return p.stdout }

// Stderr returns the parent read end of the child's stderr pipe.
func (p *stdioCommon) Stderr() io.ReadCloser { return p.stderr }

// PID returns the child's OS process identifier.
func (p *stdioCommon) PID() int { return p.pid }

// CreateTime100ns returns the child's process creation timestamp.
func (p *stdioCommon) CreateTime100ns() int64 { return p.createTime100ns }
