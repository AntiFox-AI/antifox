package agent

import (
	"context"
	"errors"
	"testing"
)

func TestResolveSpaceProxy(t *testing.T) {
	spaceProxy.RLock()
	old := spaceProxy.resolve
	spaceProxy.RUnlock()
	t.Cleanup(func() { SetSpaceProxyResolver(old) })
	SetSpaceProxyResolver(nil)
	if _, _, err := resolveSpaceProxy(WithSpace(context.Background(), 2), "http://legacy:8080", "legacy.pem"); err == nil {
		t.Fatal("space 2 silently used the legacy recording proxy")
	}
	addr, ca, err := resolveSpaceProxy(WithSpace(context.Background(), 1), "http://legacy:8080", "legacy.pem")
	if err != nil || addr != "http://legacy:8080" || ca != "legacy.pem" {
		t.Fatalf("legacy proxy: %s %s %v", addr, ca, err)
	}
	SetSpaceProxyResolver(func(ctx context.Context) (string, string, error) {
		if SpaceFromContext(ctx) != 2 {
			t.Errorf("resolver saw space %d", SpaceFromContext(ctx))
		}
		return "http://space2:8080", "space2.pem", nil
	})
	addr, ca, err = resolveSpaceProxy(WithSpace(context.Background(), 2), "http://legacy:8080", "legacy.pem")
	if err != nil || addr != "http://space2:8080" || ca != "space2.pem" {
		t.Fatalf("scoped proxy: %s %s %v", addr, ca, err)
	}
	want := errors.New("listener failed")
	SetSpaceProxyResolver(func(context.Context) (string, string, error) { return "", "", want })
	if _, _, err = resolveSpaceProxy(WithSpace(context.Background(), 2), "http://legacy:8080", "legacy.pem"); !errors.Is(err, want) {
		t.Fatalf("resolver failure not propagated: %v", err)
	}
}
