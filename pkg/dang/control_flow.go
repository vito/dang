package dang

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/vito/dang/v2/pkg/hm"
)

type ControlFrameKind int

const (
	NoControlFrame ControlFrameKind = iota
	ReturnFrame
	BlockCallFrame
	BlockInvocationFrame
)

// ControlFrame is a target for return/break/continue: a function call, a
// block-taking call, or one invocation of a block. Exceptions carry the frame
// they target and are caught by the evaluation that pushed it.
//
// A block that outlives the call it was passed to could raise an exception
// targeting a frame no longer on the stack. Checked programs cannot: a block
// with a non-local `return`/`break` that may escape is a compile error
// (effects.go), every inference entry point runs that check, and builtins
// never store the blocks they are given (TestBuiltinsNeverStoreFunctions).
// Should one slip through anyway, nothing catches the exception and it
// surfaces as an "outside of function/block-taking call" error.
type ControlFrame struct {
	ID   uint64
	Kind ControlFrameKind
}

var nextControlFrameID uint64

func NewControlFrame(kind ControlFrameKind) *ControlFrame {
	return &ControlFrame{
		ID:   atomic.AddUint64(&nextControlFrameID, 1),
		Kind: kind,
	}
}

func currentReturnFrame(ctx context.Context) *ControlFrame {
	return currentFrame(ctx).returnFrame
}

func currentBreakFrame(ctx context.Context) *ControlFrame {
	return currentFrame(ctx).breakFrame
}

func currentContinueFrame(ctx context.Context) *ControlFrame {
	return currentFrame(ctx).continueFrame
}

func currentBlockCallFrame(ctx context.Context) *ControlFrame {
	return currentFrame(ctx).blockCallFrame
}

// enterFunctionControlBoundary makes f the frame of a function body: break,
// continue and block calls never target anything outside the function.
func (f *evalFrame) enterFunctionControlBoundary() {
	f.breakFrame = nil
	f.continueFrame = nil
	f.blockCallFrame = nil
}

func controlFrameMatches(target, frame *ControlFrame) bool {
	return target != nil && frame != nil && target == frame
}

type InferControlTarget struct {
	Kind ControlFrameKind
	// Declared is a function's declared result type, which its returns'
	// values are expected to have (see enum_context.go), or nil.
	Declared hm.Type
}

const (
	inferReturnTargetContextKey   contextKey = "inferReturnTarget"
	inferBreakTargetContextKey    contextKey = "inferBreakTarget"
	inferContinueTargetContextKey contextKey = "inferContinueTarget"
)

func NewInferControlTarget(kind ControlFrameKind) *InferControlTarget {
	return &InferControlTarget{Kind: kind}
}

func currentInferReturnTarget(ctx context.Context) *InferControlTarget {
	target, _ := ctx.Value(inferReturnTargetContextKey).(*InferControlTarget)
	return target
}

func currentInferBreakTarget(ctx context.Context) *InferControlTarget {
	target, _ := ctx.Value(inferBreakTargetContextKey).(*InferControlTarget)
	return target
}

func currentInferContinueTarget(ctx context.Context) *InferControlTarget {
	target, _ := ctx.Value(inferContinueTargetContextKey).(*InferControlTarget)
	return target
}

func contextWithInferReturnTarget(ctx context.Context, target *InferControlTarget) context.Context {
	return context.WithValue(ctx, inferReturnTargetContextKey, target)
}

func contextWithInferBreakTarget(ctx context.Context, target *InferControlTarget) context.Context {
	return context.WithValue(ctx, inferBreakTargetContextKey, target)
}

func contextWithInferContinueTarget(ctx context.Context, target *InferControlTarget) context.Context {
	return context.WithValue(ctx, inferContinueTargetContextKey, target)
}

func contextWithInferFunctionControlBoundary(ctx context.Context) context.Context {
	ctx = contextWithInferReturnTarget(ctx, nil)
	ctx = contextWithInferBreakTarget(ctx, nil)
	ctx = contextWithInferContinueTarget(ctx, nil)
	return ctx
}

func isBreakException(err error) bool {
	var br *BreakException
	return errors.As(err, &br)
}

func isContinueException(err error) bool {
	var cont *ContinueException
	return errors.As(err, &cont)
}

func isControlFlowException(err error) bool {
	return isReturnException(err) || isBreakException(err) || isContinueException(err)
}
