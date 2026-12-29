package fastmcp

import (
	"context"
	"encoding/json"
)

// backendStateValue is the key under which the front server's sealed
// requestState holds the backend's own requestState.
const backendStateValue = "fastmcp.proxy.backendState"

// The backend's requestState goes to the client inside a requestState the
// front server seals, bound to the call and its caller, as Python
// FastMCP's front server seals every state it returns, a proxied
// backend's too. Without it a client could send the backend any state,
// and since the backend sees every caller of a proxy that verifies tokens
// as the same caller, one caller's state would work for another.

// sealState returns state, the backend's requestState for the call b,
// sealed by the front server for the caller in ctx.
func sealState(ctx context.Context, b binding, state string) string {
	r, ok := requestFrom(ctx)
	// A call outside a front request, which only Go code can make, has
	// no front server to seal with.
	if state == "" || !ok || r.server == nil {
		return state
	}
	raw, _ := json.Marshal(state)
	return r.server.seal(boundToCaller(ctx, b), nil, map[string]json.RawMessage{backendStateValue: raw})
}

// openState returns the backend's requestState inside state, which the
// front server must have sealed for the call b and the caller in ctx. It
// returns the protocol's invalid params error for any other state.
func openState(ctx context.Context, b binding, state string) (string, error) {
	r, ok := requestFrom(ctx)
	if state == "" || !ok || r.server == nil {
		return state, nil
	}
	env, err := r.server.unseal(state, boundToCaller(ctx, b))
	if err != nil {
		return "", err
	}
	var inner string
	// The front server seals a state for this binding only here, so the
	// value is always a string.
	_ = json.Unmarshal(env.Values[backendStateValue], &inner)
	return inner, nil
}

// calledName returns the name that the client's request called, which a
// namespace or a mount changes before the provider sees it, or name, the
// provider's own, outside a client's request. Binding the state to the
// called name keeps a state that one proxy returned from working on
// another proxy's component of the same inner name, whose backend may
// differ.
func calledName(ctx context.Context, name string) string {
	if called := clientCall(withClientCall(ctx)).Name; called != "" {
		return called
	}
	return name
}
