package app

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func networkLockCount(a *App) int {
	count := 0
	a.net.vmNetworkLocks.Range(func(_, _ any) bool { count++; return true })
	return count
}

func TestVMNetworkLocksReclaimInactiveNames(t *testing.T) {
	a := &App{}
	for i := 0; i < 512; i++ {
		unlock := a.lockVMNetwork(fmt.Sprintf("fake-vm-%d", i))
		unlock()
	}
	if count := networkLockCount(a); count != 0 {
		t.Fatalf("512 个模拟名称操作结束后仍保留 %d 把锁", count)
	}
}

func TestVMNetworkLockKeepsWaitingCallersTogether(t *testing.T) {
	a := &App{}
	var active, overlaps atomic.Int32
	var workers sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 32; i++ {
		workers.Go(func() {
			<-start
			for round := 0; round < 100; round++ {
				unlock := a.lockVMNetwork([]string{" VM ", "vm", "Vm"}[round%3])
				if active.Add(1) != 1 {
					overlaps.Add(1)
				}
				runtime.Gosched()
				active.Add(-1)
				unlock()
			}
		})
	}
	close(start)
	workers.Wait()
	if overlaps.Load() != 0 {
		t.Fatalf("同一 VM 出现 %d 次重叠操作", overlaps.Load())
	}
	if count := networkLockCount(a); count != 0 {
		t.Fatalf("所有调用结束后仍保留 %d 把锁", count)
	}
}

func TestVMNetworkLockReferenceIncludesWaiters(t *testing.T) {
	a := &App{}
	first := a.lockVMNetwork("fake-vm")
	secondEntered, releaseSecond, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		unlock := a.lockVMNetwork("FAKE-VM")
		defer unlock()
		close(secondEntered)
		<-releaseSecond
	}()
	deadline := time.Now().Add(time.Second)
	for {
		a.net.vmNetworkLocksMu.Lock()
		entry, _ := a.net.vmNetworkLocks.Load("fake-vm")
		refs := entry.(*vmNetworkLock).refs
		a.net.vmNetworkLocksMu.Unlock()
		if refs == 2 {
			break
		}
		if time.Now().After(deadline) {
			first()
			close(releaseSecond)
			<-done
			t.Fatal("等待者没有被计入引用")
		}
		runtime.Gosched()
	}
	first()
	<-secondEntered
	if count := networkLockCount(a); count != 1 {
		t.Errorf("仍有持有者时锁条目数为 %d", count)
	}
	close(releaseSecond)
	<-done
	if count := networkLockCount(a); count != 0 {
		t.Fatalf("最后一个调用结束后条目数为 %d", count)
	}
}
