// Package lease carries the lifetime of one refresh lease grant from the
// runtime to the source work that a read under that grant starts.
//
// A reactive source keeps an event stream or a poll open after its read
// returns. That work belongs to the lease holder. The runtime therefore puts
// the grant lifetime on the read context, and the source ends its background
// work when the grant ends. The next read under a new grant starts it again.
package lease

import "context"

type lifetimeKey struct{}

// WithLifetime returns a copy of ctx that carries the lifetime of the lease
// grant that the read runs under. The lifetime ends when the grant ends.
func WithLifetime(ctx, lifetime context.Context) context.Context {
	return context.WithValue(ctx, lifetimeKey{}, lifetime)
}

// Lifetime returns the lease grant lifetime that ctx carries. It reports false
// when no lease grant bounds the read.
func Lifetime(ctx context.Context) (context.Context, bool) {
	lifetime, ok := ctx.Value(lifetimeKey{}).(context.Context)
	return lifetime, ok && lifetime != nil
}
