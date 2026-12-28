package demo

import (
	"context"
	"errors"
	"sync"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/embedded"
)

// versions is a tracer provider whose service.version can change while the
// process runs. A real service gets a new version by being replaced; a demo
// scenario only has to look that way.
type versions struct {
	embedded.TracerProvider
	fault *Fault
	base  *resource.Resource
	opts  []sdktrace.TracerProviderOption

	mu   sync.Mutex
	made map[string]*sdktrace.TracerProvider
}

// setTracing sends the runtime's spans through opts, from the version that the
// current fault names, or else the one in res.
func (rt *Runtime) setTracing(res *resource.Resource, opts ...sdktrace.TracerProviderOption) {
	rt.tracing = &versions{fault: rt.Fault, base: res, opts: opts, made: map[string]*sdktrace.TracerProvider{}}
	rt.Tracer = rt.tracing.Tracer("incidentlens/demo/" + rt.Service)
}

func (v *versions) current() *sdktrace.TracerProvider {
	version := v.fault.Current().Version
	v.mu.Lock()
	defer v.mu.Unlock()
	tp, ok := v.made[version]
	if !ok {
		res := v.base
		if version != "" {
			if merged, err := resource.Merge(res, resource.NewSchemaless(attribute.String("service.version", version))); err == nil {
				res = merged
			}
		}
		tp = sdktrace.NewTracerProvider(append([]sdktrace.TracerProviderOption{sdktrace.WithResource(res)}, v.opts...)...)
		v.made[version] = tp
	}
	return tp
}

func (v *versions) Tracer(name string, opts ...trace.TracerOption) trace.Tracer {
	return versionTracer{v: v, name: name, opts: opts}
}

// Shutdown sends what is still buffered.
func (v *versions) Shutdown(ctx context.Context) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	var errs []error
	for _, tp := range v.made {
		errs = append(errs, tp.Shutdown(ctx))
	}
	return errors.Join(errs...)
}

type versionTracer struct {
	embedded.Tracer
	v    *versions
	name string
	opts []trace.TracerOption
}

func (t versionTracer) Start(ctx context.Context, name string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	return t.v.current().Tracer(t.name, t.opts...).Start(ctx, name, opts...)
}
