package netuplink

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func lockCount(l *KeyedLock) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.entries)
}

func TestKeyedLocksReclaimInactiveNames(t *testing.T) {
	var a KeyedLock
	for i := 0; i < 512; i++ {
		unlock := a.Lock(fmt.Sprintf("fake-vm-%d", i))
		unlock()
	}
	if count := lockCount(&a); count != 0 {
		t.Fatalf("512 个模拟名称操作结束后仍保留 %d 把锁", count)
	}
}

func TestKeyedLockKeepsWaitingCallersTogether(t *testing.T) {
	var a KeyedLock
	var active, overlaps atomic.Int32
	var workers sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 32; i++ {
		workers.Go(func() {
			<-start
			for round := 0; round < 100; round++ {
				unlock := a.Lock([]string{" VM ", "vm", "Vm"}[round%3])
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
	if count := lockCount(&a); count != 0 {
		t.Fatalf("所有调用结束后仍保留 %d 把锁", count)
	}
}

func TestKeyedLockReferenceIncludesWaiters(t *testing.T) {
	var a KeyedLock
	first := a.Lock("fake-vm")
	secondEntered, releaseSecond, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		unlock := a.Lock("FAKE-VM")
		defer unlock()
		close(secondEntered)
		<-releaseSecond
	}()
	deadline := time.Now().Add(time.Second)
	for {
		a.mu.Lock()
		refs := a.entries["fake-vm"].refs
		a.mu.Unlock()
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
	if count := lockCount(&a); count != 1 {
		t.Errorf("仍有持有者时锁条目数为 %d", count)
	}
	close(releaseSecond)
	<-done
	if count := lockCount(&a); count != 0 {
		t.Fatalf("最后一个调用结束后条目数为 %d", count)
	}
}
