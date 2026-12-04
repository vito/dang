package dang

import (
	"context"
	"fmt"
	"time"
)

// TimeModule is the "Time" namespace: what waits on the clock. Dates and
// instants are values of the prelude's DateTime; this holds only what blocks.
var TimeModule = NewType("Time", ObjectKind)

func registerTime() {
	TimeModule.SetTypeDocString("functions that wait on the clock")

	// Time.sleep(ms: Int!) -> Null
	StaticMethod(TimeModule, "sleep").
		Doc("waits ms milliseconds. It blocks, so @nonblocking code (a component's update or view) can't call it: have the host wait instead, with Live's after(ms, msg)").
		Example(`Time.sleep(1)`).
		Blocks("use `after(ms, msg)`, a command whose msg the host sends to update once ms have passed").
		Params("ms", NonNull(IntType)).
		Returns(Nullable(TypeVar('n'))).
		Impl(func(ctx context.Context, args Args) (Value, error) {
			ms := args.GetInt("ms")
			if ms < 0 {
				return nil, fmt.Errorf("Time.sleep: ms must not be negative, got %d", ms)
			}
			timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
			defer timer.Stop()
			select {
			case <-timer.C:
				return NullValue{}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
}
