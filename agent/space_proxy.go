package agent

import (
	"context"
	"fmt"
	"sync"
)

var spaceProxy struct {
	sync.RWMutex
	resolve func(context.Context) (addr, caCert string, err error)
}

// SetSpaceProxyResolver installs the host's per-run recording proxy resolver.
// The returned configuration is local to a run; shared agents are never mutated.
func SetSpaceProxyResolver(resolve func(context.Context) (addr, caCert string, err error)) {
	spaceProxy.Lock()
	spaceProxy.resolve = resolve
	spaceProxy.Unlock()
}

func resolveSpaceProxy(ctx context.Context, fallbackAddr, fallbackCA string) (string, string, error) {
	spaceProxy.RLock()
	resolve := spaceProxy.resolve
	spaceProxy.RUnlock()
	if resolve != nil {
		return resolve(ctx)
	}
	if SpaceFromContext(ctx) > 1 && fallbackAddr != "" {
		return "", "", fmt.Errorf("recording proxy resolver missing for space %d", SpaceFromContext(ctx))
	}
	return fallbackAddr, fallbackCA, nil
}
