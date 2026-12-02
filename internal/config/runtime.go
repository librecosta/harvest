package config

import (
	"errors"
	"math"
	"runtime/debug"
)

// Runtime configures the Go process resource policy when explicitly set.
type Runtime struct {
	GCPercent      *int   `mapstructure:"gc_percent"`
	MemoryLimitMiB *int64 `mapstructure:"memory_limit_mib"`
}

func (r *Runtime) Validate() error {
	if r == nil {
		return nil
	}
	if r.GCPercent != nil && *r.GCPercent < -1 {
		return errors.New("runtime.gc_percent must be -1 or nonnegative")
	}
	if r.MemoryLimitMiB != nil && (*r.MemoryLimitMiB <= 0 || *r.MemoryLimitMiB > math.MaxInt64/(1<<20)) {
		return errors.New("runtime.memory_limit_mib must be a positive MiB count")
	}
	return nil
}

func (r *Runtime) Apply() {
	if r == nil {
		return
	}
	if r.GCPercent != nil {
		debug.SetGCPercent(*r.GCPercent)
	}
	if r.MemoryLimitMiB != nil {
		debug.SetMemoryLimit(*r.MemoryLimitMiB << 20)
	}
}
