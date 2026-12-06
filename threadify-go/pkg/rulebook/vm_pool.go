package rulebook

import (
	"fmt"
	"runtime"
	"sync"

	"modernc.org/quickjs"
)

const (
	warmVMPoolSize           = 64
	maxSafeQuickJSStackSlots = 5000
)

// vmPool pre-warms single-use QuickJS VMs with the `@threadify/rules` SDK
// bytecode already evaluated. Each acquired VM is used for at most one
// evaluation and then closed asynchronously, preserving strict state isolation
// across evaluations and multi-instance replicas.
type vmPool struct {
	once     sync.Once
	readyCh  chan *quickjs.VM
	signalCh chan struct{}
	closeCh  chan *quickjs.VM
}

var defaultVMPool vmPool

func (p *vmPool) ensureStarted() {
	p.once.Do(func() {
		p.readyCh = make(chan *quickjs.VM, warmVMPoolSize)
		p.signalCh = make(chan struct{}, 1)
		p.closeCh = make(chan *quickjs.VM, warmVMPoolSize*2)

		for range 2 {
			go func() {
				for vm := range p.closeCh {
					_ = vm.Close()
				}
			}()
		}

		numWarmers := min(max(2, runtime.GOMAXPROCS(0)-2), 8)
		for range numWarmers {
			go p.warmer()
		}
		p.poke()
	})
}

func (p *vmPool) poke() {
	select {
	case p.signalCh <- struct{}{}:
	default:
	}
}

func (p *vmPool) warmer() {
	for range p.signalCh {
		for len(p.readyCh) < cap(p.readyCh) {
			vm, err := newBaseVM()
			if err != nil {
				break
			}
			select {
			case p.readyCh <- vm:
				if len(p.readyCh) < cap(p.readyCh) {
					p.poke()
				}
			default:
				p.release(vm)
			}
		}
	}
}

func (p *vmPool) acquire(limits Limits) (*quickjs.VM, error) {
	p.ensureStarted()
	select {
	case vm := <-p.readyCh:
		p.poke()
		applyLimits(vm, limits)
		return vm, nil
	default:
		p.poke()
		return newColdVM(limits)
	}
}

func (p *vmPool) release(vm *quickjs.VM) {
	if vm == nil {
		return
	}
	p.ensureStarted()
	select {
	case p.closeCh <- vm:
	default:
		_ = vm.Close()
	}
}

func newBaseVM() (*quickjs.VM, error) {
	sdk, err := compiledSDK()
	if err != nil {
		return nil, fmt.Errorf("load rules SDK: %w", err)
	}
	vm, err := quickjs.NewVM()
	if err != nil {
		return nil, err
	}
	if _, err := vm.EvalBytecode(sdk); err != nil {
		_ = vm.Close()
		return nil, fmt.Errorf("load rules SDK: %w", err)
	}
	return vm, nil
}

func newColdVM(limits Limits) (*quickjs.VM, error) {
	vm, err := newBaseVM()
	if err != nil {
		return nil, err
	}
	applyLimits(vm, limits)
	return vm, nil
}

func applyLimits(vm *quickjs.VM, limits Limits) {
	vm.SetMemoryLimit(limits.Memory)
	if limits.Stack > 0 && limits.Stack < maxSafeQuickJSStackSlots {
		vm.SetMaxStackSize(limits.Stack)
	} else {
		// 0 restores modernc.org/libquickjs.MaxStackSlots (5000 JS frames),
		// preventing byte-valued stack configs (e.g. 512<<10) from overflowing
		// the Go goroutine stack on infinite JS recursion.
		vm.SetMaxStackSize(0)
	}
}
