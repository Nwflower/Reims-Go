package prociso

// NullIOManagedProcess shares the single waiter and OS identity of a managed
// stdio process. Its pipe fields stay nil and no stream accessors are exposed.
type NullIOManagedProcess struct {
	child StdioManagedProcess
}

func (p *NullIOManagedProcess) PID() int               { return p.child.PID() }
func (p *NullIOManagedProcess) CreateTime100ns() int64 { return p.child.CreateTime100ns() }
func (p *NullIOManagedProcess) Wait() (int, error)     { return p.child.Wait() }
func (p *NullIOManagedProcess) Kill() error            { return p.child.Kill() }
