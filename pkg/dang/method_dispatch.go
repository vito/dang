package dang

import "context"

// MethodDispatch is asked about each method selected from an object through
// anything but `self`: a call, a reference, or a field of a `{{ }}` selection.
// It may return a Callable to run in the method's place, for an embedder whose
// object stands for one that lives elsewhere. A method called through `self`
// or by its bare name is an object calling itself, which always runs here.
type MethodDispatch func(receiver *Object, name string, method FunctionValue) (Callable, bool)

type methodDispatchKey struct{}

// ContextWithMethodDispatch returns a context whose evaluation consults
// dispatch. A nil dispatch consults nothing.
func ContextWithMethodDispatch(ctx context.Context, dispatch MethodDispatch) context.Context {
	return context.WithValue(ctx, methodDispatchKey{}, dispatch)
}

func dispatchMethod(ctx context.Context, receiver ValueScope, name string, method FunctionValue) (Callable, bool) {
	dispatch, _ := ctx.Value(methodDispatchKey{}).(MethodDispatch)
	object, isObject := receiver.(*Object)
	if dispatch == nil || !isObject {
		return nil, false
	}
	return dispatch(object, name, method)
}
