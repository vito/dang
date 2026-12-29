---
name: dang-internals
description: Non-obvious invariants in Dang's compiler — multi-pass hoisting, the Fork/Clone/dynamic-scope-cell model, the effect/escape checks (top-level immutability, closure purity, `{{ }}` purity), `Module.Eq` subtyping, and evaluation cancellation. Use when editing `pkg/dang/` infer/eval/scope code, adding a new type-like declaration, adding a builtin that takes a block, adding a path that evaluates user code or caches its result, or debugging mutation/scoping/purity/cancellation issues.
---

# Dang Internals — Hoisting and Scoping

The non-obvious invariants in `pkg/dang/`: how the compiler resolves forward
references (multi-pass hoisting), how copy-on-write mutation interacts with
closures (shared vs fresh dynamic-scope cells), and how the compile-time
effect checks keep shared writes out of escaping closures and `{{ }}` fields.

## Multi-pass hoisting

Top-level type-like declarations are hoisted before bodies are inferred, so
mutual references and out-of-order declarations work. Hoisting runs in two
passes.

### Form classification

In `pkg/dang/block.go`, `classifyForms()` splits a block's forms into
`Types`, `Functions`, etc. **Anything that introduces a named type must be
classified as a Type**, or downstream code that references it during the
type phase will fail with "not found":

```go
case *ClassDecl, *InterfaceDecl, *UnionDecl, *ScalarDecl:
    classified.Types = append(classified.Types, f)
```

When adding a new type-like declaration kind, this is the first place to
edit. Symptom of missing it: forward references work in isolation but break
when the declaration order shifts.

### Pass 0 vs pass 1

`Hoist(ctx, env, fresh, pass int)` is called twice on each Type form.

- **Pass 0** — register the *name*. Create the module, add it to the type
  environment, register a scheme. **Do not** populate fields, link
  implementations, or validate — those types may not exist yet.
- **Pass 1** — populate body, link interface implementations / union
  members, run validation (interface-implements, union-member-is-object).

`InterfaceDecl.Hoist` and `ClassDecl.Hoist` follow this exact split. New
type-like decls should too.

### The "hoist vs infer timing" gotcha

If forward references break, you're probably accessing a type during pass 0
of *another* declaration before that type's pass 0 has run, or trying to
read interface relationships before pass 1. Move the work to pass 1, or to
`Infer` if it can wait that long.

## Scoping: Clone, Fork, and the dynamic-scope cell

The eval environment has two distinct scoping mechanisms and a separate
dynamic-scope slot for `self`. Mixing them up causes subtle mutation bugs.

### Two env operations

| Op | What it does | When |
|---|---|---|
| `Clone()` | New scope frame, same dynamic-scope cell | Entering a block or function call (lexical scoping). Assignments walk outward via `Reassign()`. |
| `Fork()` | Execution boundary, same dynamic-scope cell | Entering a method body. Reassignments stay local — caller's reference is unaffected. |

### Two dynamic-scope ops

`self` doesn't live in lexical scope — it's a separate cell on the env.

| Op | What it does | When |
|---|---|---|
| `NewDynamicScope(v)` | Creates a **fresh** cell with `v` as `self` | Entering a method (`BoundMethod.Call`) or constructor (`ConstructorFunction.Call`) |
| `SetDynamicScope(v)` | Updates the existing shared cell | `self.field = value` (copy-on-write assignment) |

### Why the cell must be shared within a method

When a closure (block argument) runs inside a method, each invocation clones
the captured env. If those clones each had their own `self` cell, mutations
in one iteration would be invisible to the next:

```dang
type Builder {
  items: [String!]! = []
  addAll(source: [String!]!): Builder! {
    source.each { item => self.items += [item] }   # must accumulate
    self
  }
}
```

`Clone` and `Fork` both share the dynamic-scope cell (a `*DynamicScope`
pointer). Only `NewDynamicScope` creates a fresh one. So everything inside
a single method call — closures, nested `.each`, user blocks, and nested
functions declared in the body (`FunctionValue.Nested`, which run on a derive
of their closure rather than through `BoundMethod.Call`) — sees the same
`self`, while distinct method calls are isolated.

### Whose `self` a function runs against

Always the `self` where it was written, never the caller's:

- Blocks and nested functions close over their scope, `self` cell included.
- A method referenced by bare name (`helper(1)`, `&helper`) or through
  `self` (`&self.helper`) is bound to the referencing scope
  (`FunctionValue.SelfScope`, see `bindLexicalSelf`); calls dispatch on that
  scope's `self`, read at call time. So a ref stored on another object and
  invoked from its methods still runs against the object it came from.
- `&obj.helper` with any other receiver is a `BoundMethod` on that value;
  values are immutable, so binding it early is equivalent.

### Copy-on-write field assignment

`obj.a.b.c = v` clones every object on the path, sets the leaf, and
reassigns the root binding. Sibling fields not on the path are shared, not
deep-copied. When the root is `self`, the new clone replaces the dynamic
scope via `SetDynamicScope` — that's how methods "mutate" the receiver
without aliasing back to the caller.

### Bare vs `self.` field assignment in methods

Both fork `self` and produce the same result:

- `self.field = value` takes the copy-on-write path explicitly.
- Bare `field = value` resolves through the method's outermost frame
  (`newSelfFrame`, `selfParent`), whose effective parent is the *current*
  value of the `self` cell rather than a fixed receiver frame
  (`Object.nextFrame`). So bare reads see `self.x = v` writes, and a bare
  write that reaches a field of `self` forks it (`forkWithField`) and puts
  the fork in the cell. Receiver frames are never written in place — an
  alias of `self` (`let r = self`, a stored or returned `self`) keeps the
  generation it captured.
- A local/arg shadowing the field is found first and rebound, no fork.

Use `self.` when a parameter shadows a field name (`new(x: Int!) { self.x = x }`).

### Builtins live in a parent frame

`NewValueScope` binds builtin functions and the prelude's bindings in a
`builtins` frame, the builtin imports in a frame derived from it (also marked
`builtins`), and returns a derive of that, so a module's own declarations go
in a frame *of their own* and shadow builtins (`let loop = 1`,
`pub toString(...)`) and builtin imports (`type JSON {...}`), in every file of
the module. Never bind builtins into the module frame itself: `FieldDecl.Eval`
skips names its frame already binds, so a same-named declaration would be
silently dropped at eval while inference still used it. Copy-on-write treats
the builtins frames as roots.

The **builtin imports** (`builtin_imports.go`) are the static modules
(`StaticModules`: `JSON`, `YAML`, `TOML`, `Random`, `UUID`), installed by the
import installer as qualified-only imports
(`installBuiltinImportType`/`installQualifiedImportValueScope`) before
a module's explicit imports, wherever those go. Each name is the host as a
type and, as a value, its namespace (`builtinNamespaceType`): a namespace
module such as `Random` is both; a builtin **scalar** host (`JSON`, `YAML`,
`TOML`: the scalar of valid text in that format, validated by a Go-native
`new()` hook, `SetGoScalarHook`) keeps its statics on its meta-type and its
`Statics()` object, as any type's name does, so `JSON.encode` resolves
static-first (`Select.infer`) and `JSON!` is the scalar. A builtin import's
name always resolves to the module's declaration of it if any, else the
explicit (or auto-) import of that name, else the builtin import:

- Single file and REPL (imports go in the module frame):
  `NewPreludeTypeScope` returns `module → builtin imports → prelude`, and
  `NewValueScope` mirrors it.
- Directory modules and `LoadDir` sessions (imports go in a per-file frame
  looked up after the module's declarations): each file's import frame gets
  the builtin imports first (`newFileImportsScope`,
  `installBuiltinImportValues` in `evaluateDirectory` and `NewSession`), and
  the module's own chain has none (`withoutBuiltinImports` in
  `prepareFileScopes`, `newDirectoryValueScope`).

They carry a qualified import origin, are not in `Prelude`, and an import's
namespace (schema or native module) never holds them.

Rules that ride on this:

- **Unqualified imports never shadow builtins** (`isBuiltinValueName` in
  `import_install.go`, for inference *and* eval — they must agree); the
  qualified name still reaches the import.
- **Unqualified imports never override an import's namespace**, in the
  import's frame or one it resolves through (a builtin import, or an import
  around a nested block's): `resolvesToImportNamespace` at inference, from
  value origins, and `bindsImportNamespace` at eval, from the
  `Object.importNamespaces` marks `installQualifiedImportValueScope` sets.
  Types get it from `installUnqualifiedImportTypesFromModule`'s `NamedType`
  check. No name is special-cased.
- **Code the parser synthesizes never names a builtin directly**, since a
  user binding may shadow it: it uses a `$`-alias from `builtinAliases`
  (see the `language-versions` skill, gate checklist step 3).

## `{{ }}` is always parallel

Every `{{ }}` evaluates its fields concurrently, whether it is a standalone
record literal or a chained `recv.{{ … }}` selection, and a selection over a
list fans out across the elements. The shared primitive is `evalParallel`
(eval.go): it runs N tasks concurrently, returns their results in index order,
and **fails fast** — the first error cancels the context handed to the
still-running tasks, with the cause `errSiblingFailed`. That cancellation is
for in-flight I/O (GraphQL queries) only: the interpreter's checkpoint (see
"Cancellation" below) ignores it unless the context the `{{ }}` was evaluated
under is done too (`parallelTask`), so pure Dang code in the other tasks runs
to completion. Every task is awaited, then one error is chosen
deterministically: the lowest-index *genuine* error, preferring it over the
noise our own cancellation may have induced in siblings — errors wrapping
`context.Canceled` or `errSiblingFailed`, and `CancelledError`s (when the whole
evaluation is cancelled, every task reports one) — so the real cause is never
masked by cancellation noise from a lower index.
A Go panic in a task (an interpreter bug) cancels the siblings the same way and
is raised again on the calling goroutine once all are done, as a `*TaskPanic`
with the original value and stack, so an embedder can recover it; it never
becomes an error, which `rescue` could catch.
`n <= 1` runs inline. Callers fork the scope per task (`forkTaskScope`: a sealed
`Derive(true)` plus a **task-private `self` cell** seeded with the enclosing
`self`) so a task's incidental writes — bare or `self.x = v` — stay private
while the receiver and lexical scope are only read. Without the private cell, a
`self.x = v` in a task would write the enclosing method's shared cell (a race,
and a leak past the `{{ }}`). Name resolution from the task frame threads that
private cell (see `nextFrame`), and a sealed frame still forks `self` for a
bare *field* write (`resolvesToSelfField`) while keeping local/arg writes
local, so bare and `self.` forms see each other inside a task exactly as in a
method body. Record-literal fields use `recordFieldScope` (block.go): the record
frame first for siblings, then the private fork, with writes and `self` routed
to the fork. A closure created *outside* the `{{ }}` still writes its own scope
when a task calls it; those writes are unordered across tasks, so the
`DynamicScope` cell is mutex-guarded (leaf lock) and field writes install their
fork with a compare-and-swap. Checked programs never do this: the compiler
rejects shared writes from `{{ }}` fields (see "Effects and escapes" below), so
the locks are a memory-safety backstop, not a semantics.

The selection paths (`ObjectSelection.evalFieldsBySelection`, the `ListValue`
case of `evalSelectionOnValue`, and the inline-fragment-over-list case) are thin
wrappers over `evalParallel`. The GraphQL receiver stays special-cased: one
batched query, parallelism handled server-side.

### Object literals: parallel lazy evaluation

`ObjectLiteral.Eval` does not evaluate fields top-to-bottom. Each field is
installed as a lazy initializer in the new object (`BindLazy`) and all are
forced concurrently (via `evalParallel`). Dependency order is *emergent*:
forcing a field that references a sibling forces that sibling first and shares
the single result, so independent fields run in parallel while dependents wait.
`force` publishes each value, so the object ends up with every field regardless
of completion order.

Multi-field selection differs in one way: its fields are independent reads off
the same receiver, so there is no inter-field dependency graph — `evalParallel`
fans them out directly rather than through `BindLazy`.

Two things to preserve when touching this:

- **`Object` is concurrency-safe by necessity.** `Lookup`/`force`/`Bind` and
  the other map accessors take `Object.mu` only for brief snapshots/commits —
  never across `Init`, which runs arbitrary user code that re-enters the scope
  and would deadlock. A pending initializer runs at most once to completion —
  the first forcer marks it running, later ones wait for its `ready` channel —
  and its result (value *or* error) is memoized; `pendingInit.mu` guards only
  that state, never across `Init` either. The exception is a run **cut short**
  (`cutShort`: the evaluation was cancelled, or a `{{ }}` sibling's failure
  cancelled its I/O): that error says nothing about the binding, so `force`
  abandons the run instead of memoizing it, waking its waiters to retry, and
  the next read runs the initializer again from the start (repeating whatever
  side effects the cut-short run had). A genuine
  error raised while a sibling's cancellation is pending is still memoized.
  Waiters stop waiting when their own evaluation is cancelled. An imported
  module's top-level code (`dangModule.valueScope`) follows the same rules.
  Don't add a path that touches `Values`/`Pending` without `Object.mu`.
- **A field's own name resolves outward.** During a field's evaluation its own
  name is redirected to the enclosing scope, so `users: users.{{...}}` reads
  the outer `users` instead of recursing into itself. Siblings still see the
  field. (The layered predecessor got this for free by not publishing a field
  until after its turn; the lazy version makes it explicit.)

### Two cycle detectors, two jobs

- **Static (inference).** `objectFieldOrder` and
  `inferTypeBodiesAndVariablesResilient` build a `slotDepGraph` and
  topologically sort it. This is what lets a field reference a later-declared
  sibling (and a type's method an unannotated top-level variable), and a failed
  sort *is* the cycle (a cycle through a type body is cut at the variable's
  edge to the type: the variable only needs the type's declared signature;
  a variable placed before a type body is inferred tentatively, and again
  after every type body if that fails, since the edges are by name; until it
  has a type its name is reserved, `FieldDecl.reserve` (in a session,
  `sessionEntry.reserve`), so nothing reads an import, a builtin or an earlier
  entry's binding in its place; a session's initializers and statements are
  the exception: they run in source order, so they depend on, and are inferred
  against, what each name is bound to where they are written, and
  `sessionEntry.checkOrder` rejects code reached or kept across a redefinition
  it wasn't checked against, `session_order.go`). The
  sort — not a separate check — is why the graph exists; cycle detection is its
  byproduct. Object-field cycles are always caught here (a function body can't
  reach object fields), so eval never sees one.
- **Dynamic (eval).** `force` threads a `forceChain` through the context and
  errors if the chain re-enters a pending it is already forcing. This catches
  cycles the static graph can't see — module-level cycles routed through an
  auto-called function (`module_lazy_cycle`) — and is what stops a
  self-referential force from waiting for itself. A cycle split across `{{ }}`
  fields (field 1 runs `a` and waits for `b`, field 2 runs `b` and reads `a`)
  is invisible to any one chain, so a force about to wait first walks the
  wait-for graph (`awaitInit`: edges from each initializer on a blocked chain
  to what it waits for) and errors if that leads back to its own chain.
  Goroutines of a `{{ }}` inside an initializer inherit its chain, so they
  count as part of it. Which force detects such a cycle depends on
  scheduling, so the binding the error names — and whether a `rescue` in one
  of the initializers catches it — does too.

## Cancellation

A host can stop an evaluation through its context (a timeout or a cancel).
It is checked at one place, `enterCall` → `checkpoint` (cancel.go): every
evaluation of a user-defined body goes through it (function, method and
constructor calls, every block invocation, so `loop` iterations and
block-taking builtins), and code between two calls is bounded. Keep it that
way — a new path evaluating a user body must go through `enterCall`, not add
checks of its own.

- **Cheap by construction.** The fast path is one non-blocking `ctx.Err()`.
  It stays O(1) at any recursion depth because `frameContext` answers
  `Done`/`Err`/`Deadline` from `src`, the nearest non-frame context below it,
  instead of delegating frame by frame.
- **Cancellation aborts.** It surfaces as a `*CancelledError` (unwrapping to
  the context's error and cause), which is never rescued (`isCancelled`), and
  `RescueExpr` also refuses to rescue anything once `evalCancelled(ctx)` —
  whatever failed (a call or query cut short) failed because of it.
  Otherwise `loop { x rescue null }` would spin forever.
- **`{{ }}` sibling cancellation is not an abort.** See `evalParallel` above:
  `cancellation` ignores a task context done with `errSiblingFailed` unless
  `parallelTask.watch` is done too. Use the task's own context for its cause
  (`parallelTask.ctx`); `context.Cause(ctx)` on a frame context walks every
  frame.
- **Never memoize a cancellation.** Lazy initializers and imported modules
  abandon cut-short runs (see "Object literals" above); anything else that
  caches an evaluation's outcome must do the same (`cutShort`).

## Effects and escapes (compile-time purity)

Three checks, layered so that none needs to track function values through
storage. Files: `purity.go` (layer 1), `effects.go` (layer 2 and the shared
machinery), `fields_purity.go` (layer 3). `hm.FunctionType` carries an opaque
`hm.Effect` that hm only copies through `Apply`/`Normalize` (`Eq` ignores it);
Dang's `*Effect` is either a **closure effect** (a function body: what it
writes outside itself, which outer parameters it calls, any non-local
`return`/`break`) or a **parameter effect variable** (a function-typed param,
with "must be pure" reasons once discovered).

1. **Top-level bindings are immutable from functions.** `checkTopLevelWrite`
   rejects an assignment whose root resolves (`resolveBinding`) to the
   top-level frame (or a frame it extends) when inferring inside a function,
   method, constructor or type body (`withFunctionBody`). Top-level script
   code — top-level statements and blocks inside them, at the REPL prompt and
   in doc snippets too — may still reassign; declarations' initializers may
   not (see below). Statics (`self { }` members) can't be
   written from outside at all (`checkStaticWrite`); a static method's
   `self` writes fork per call like an instance method's. Consequence: **named
   functions and methods never write shared state** — their only writes are
   locals and their own `self` fork (methods/constructors own their receiver
   frame, `methodSelfFrame`). For a type (object or scalar) declared inside a
   function body that takes one more rule: its code (methods, `new()`, field
   defaults, statics)
   is **sealed** (`effFrame.sealed`, `withTypeBodyEffFrame`) — it can't write
   or call anything writing outside the type, and an outer block param it
   calls must be pure — since its values can be stored, returned and used
   concurrently like any other.
   Top-level declarations are lazy fields, then forced where they are written,
   interleaved with the top-level statements in source order
   (`evaluateTopLevelForms`, `runInSourceOrder`; a directory's files in name
   order), unless a read above forces one earlier, maybe inside a `{{ }}`
   field. Type bodies stay phased (`EvaluateFormsWithPhases`): every computed
   field before any body statement. Two syntactic
   rules (`toplevel_order.go`) make that safe without following function
   values: a declaration's initializer (blocks and fields written in it
   included) may not write any top-level binding (`checkInitializerWrite`,
   from `absorbWrite`), so initializers forced concurrently share no mutable
   state; and a binding some top-level statement writes (W, collected by
   `noteStatementWrite`; `box.n = v` writes `box`) may be read only by
   statement code — not by an initializer, nor by a function, method or type
   body, which may run during initialization (`noteTopRead` from
   `Symbol.Infer`, checked by the solver once statements are inferred). The
   one exception is a snapshot: an initializer's *direct* read (under the
   effect frame it started in — no block argument, `{{ }}` field or nested
   function/type body; `topForm.frame`) that comes before every write of the
   binding, all in its own file (`firstWriteNotAfter`). It sees the value
   from before the writes, as its place in the source says, in scripts,
   the REPL and `Session` alike. A
   top-level form is marked a declaration or statement by
   `withTopDecl`/`withTopStatement`. W lives on the solver: one directory
   module, or one REPL/literate entry.
2. **A block can use the context of its caller; a captured function must be
   able to stand on its own.** Any reference to a function that isn't a
   call's callee (`FunCall` marks that with `withAllowedFn`) makes it a value,
   even as an argument: `Symbol`, `Select`, `FunctionRef`, and a block ending
   with a declaration, go through `functionValue`. It does two things:
   - `checkEscape`: the function may not write a binding it doesn't declare,
     nor emit (`checkEscapeEmits`). A parameter referred to (or called by a
     closure referred to) gets a "must be pure" reason, `escapeWhy`.
   - `withoutPromises`: the value's type says nothing of what it does with
     what it's passed, so its function-typed parameters have **no effect**,
     which `paramEffect` reads as "may keep it". So do interfaces' methods and
     block parameters' own parameters, whose signatures never had one.
     Whatever a value goes through (joins, assignments, type arguments)
     then needs no tracking: don't add any.

   Only blocks are bound to parameters (`effectArg`): a value passed is known
   to be pure. A builtin's parameters are `builtinParam`, which requires
   nothing: builtins are assumed to call their function args sequentially and
   never store them (`TestBuiltinsNeverStoreFunctions` lists them — extend it
   when adding one). A method can't be assigned (`checkFixedMethodWrite`,
   `fixed_methods.go`), so calls of one can go by its declaration. A declared
   function in a body still can be, so `replacementKeeps` checks at the
   assignment (and at a session's redefinition) that the other requires no
   more; that is the one place a reference keeps its parameters' effects
   (`withReplacement`).
   A **block field** (`FieldDecl.BlockField`, `&decode(e: Event!): m`) is a
   block parameter of the implicit constructor that is stored, so its
   parameter always escapes (`keptBlockType`), and calls through it promise
   nothing, like any function value's.
   A function's argument defaults count as its own effect (its effect frame
   is entered before they're inferred): they run when it is called.
   **Field defaults** need no escape check of their own, because they are
   scoped like constructor parameter defaults (`field_defaults.go`): while a
   type body's non-method forms are inferred (`withTypeBody`, carrying
   `unavailableInDefaults`; methods leave it via `withoutTypeBody` in
   `inferFunctionType`, and `new()`'s body never enters it), `self`
   (`checkDefaultSelf`) and a bare name resolving to one of the type's methods
   or computed fields, or, with an explicit `new()`, to a field without a
   default (`checkDefaultName`), are compile errors, anywhere inside the
   default, and so is assigning one of the type's fields (`checkDefaultWrite`,
   from `Reassignment.Infer`). `new()`'s parameter defaults get the same
   checks (`withNewParams` in `inferNewConstructor`), and at runtime
   `ConstructorFunction.Call` evaluates them over the instance after its field
   defaults, with earlier params on top. A `self { }` block is marked with
   `withStaticsBody`: only the write check applies there. Code of a type
   declared in such a body (its methods included)
   stays under the outer body's scope, since it is created while the outer
   object is built. A `{{ }}` selection's field names belong to the receiver,
   so `inferFieldType` resolves them outside every type body
   (`outsideTypeBodies`), and infers its arguments in the enclosing scope,
   where they are evaluated. What a default reads
   is then always a value, so closures created there are ordinary closures.
3. **`{{ }}` fields.** Each field is an `effFrame{field: true}`. Inside a field:
   a write to a binding not declared within it is an error
   (`checkFieldWrite`/`declaredWithin`; blocks written directly in a field
   register their scope with it); calling a closure created outside the field
   that writes anything is an error; calling a parameter makes it "must be
   pure" (concurrently).

Effects are computed **in source order** on a stack of `effFrame`s carried in
ctx (`withEffFrame` for bodies, `withFieldFrame` for fields): writes
(`absorbWrite`) and calls (`absorbCall`) land in the innermost body frame,
dropping targets it owns (`effFrame.inside` walks `*Type.Parent`). Nested
functions aren't hoisted, so a closure's effect is complete before anything
can reference it — no fixed point. What can't be decided in place is whether
a block meets a parameter's "must be pure" requirement, because hoisting
infers callers before callees: `effectArg` records bindings on the
`effectSolver` and `solve()` propagates requirements through forwarded
parameters (a monotone boolean propagation) and reports violations, including
blocks with non-local `return`/`break` that may escape (this replaced the old
runtime "expired frame" checks).

The parameter effect also says whether its function throws the result away
(`Effect.dropsResult`, must_use.go), which `must_use.go`'s checks need of a
block's callee. `noteParamResult` (from `absorbCall`) records a call whose value
isn't dropped as a read; one that is the result of a block passed on to another
Dang function is a `resultFlow`, read if that function reads it, which
`checkDrops` settles in `solve()`. Until then an error in such a block is only
a `paramDrop`, so code that finds a dropped value must hand its error to
`reportDropped` with what `droppedBy` returns, and not take the value for dropped
otherwise. A builtin says it with `DiscardsBlock` (`builtinParam.dropsResult`),
which nothing checks against its Go code.

**Every inference entry point must solve.** `Infer`, `InferDirectoryFiles(Focused)`
and `InferFormsWithPhases` install a solver when ctx has none and solve it at
the end; nested calls reuse the outer one. `InferTopLevel` is
`InferFormsWithPhases` plus marking the top-level frame — use it for REPL-like
sessions (REPL, playground, literate docs). Errors found during inference
(escapes, field violations) go through `reportEffectError` so they're
reported with the deferred ones without failing the expression's type.

Gotchas:
- Flow-sensitive narrowing re-adds a name to a clone frame; `Type.narrowed`
  marks those so writes resolve to the real declaration, and
  `Type.narrowings` keeps the refinement itself (its binding, unrefined type
  and log tick). A refinement holds from its null check (the tick
  `Equality`/`Inequality` were inferred at) until something may null its
  binding: the solver's `narrowLog` (narrowlog.go) records, in inference
  order, nullable assignments (`noteAssignment`, including `self.x` for bare
  `x`; a write in a nested function counts only where it's called, via the
  effect's `nullTargets`) and calls of function parameters (which may write
  anything declared outside the parameter's function). `Symbol.Infer` reads
  through `readNarrowed`, which falls back to the unrefined type once
  invalidated, skipping writes in a sibling `if` branch or a branch that
  returns (`skipBranch`). Closures (block args, nested functions)
  record their reads of outer refinements on their `effFrame`;
  `exitNarrowBody` checks them against the body's own writes (a re-run) and
  `solve` against later writes for nested functions (until their block
  scope ends) and escaping blocks.
- A path of stored fields from an immutable local (`d.model`, narrowing.go
  `narrowPath`) narrows without the log: `Select.infer` sets `Select.path`
  when its receiver is such a local (no `Reassignment` rooted at its name in
  the innermost `effFrame` body declaring it, `effFrame.node`) or path, and
  the member is a stored field of a non-schema object; `applyNarrowings`
  keeps a path's refinement in `Type.pathNarrowings`, keyed by path and the
  local's declaring scheme (so a redeclaration doesn't inherit it; a
  refinement of the local in its own frame keeps that scheme in
  `Type.rootSchemes`, which `Type.Add` clears).
- Expected types that depend on the callee's result (`resultHint`,
  expected_type.go): `emit` hands its operand "what values of this type
  constructor go to here", and `FunCall.Infer` hands a method's receiver what
  is expected of the call when the method returns its receiver's own type
  and its parameters hold the type's parameters only contravariantly
  (`withReceiverHint`, `returnsReceiver`), so `x.map { … }.rescuing { … }`
  pins map's result.
  `FunCall.pinResultToExpected` and `blockResultHint` resolve them through
  `expectedResultOf`; `expectedTypeOf` sees only plain ones.
- Whether a call may leave a parameter out is up to the declaration, not the
  parameter's type by then: `RecordType.Defaulted` and `Required` (an `x: a`
  without a default) record it, and whatever rebuilds a signature's record
  must carry them. `requiredCallArgument` reads them, for calls, bare
  references and conformance. Equal function types may differ in them, so
  whatever takes one of two types for both must join them
  (`hm.JoinCallRules`, as `hm.MergeTypes` does): a parameter is required if
  either requires it, and defaulted only if both default it. At runtime a
  function value's `IsAutoCallable` only asks whether it *can* run without
  arguments (`needsArgument`): the type it was read as, not its own, said
  whether to call it.
- What a parameter with a default takes is in its type, for functions, methods
  and constructors alike: `paramSignatureType` makes a `T!` a `T`, and an `a` or
  `a!` an `a?`, in the signature, since leaving it out or passing null selects
  the default. The body keeps the declared type, unless `a` is the function's
  own variable and the default may itself be null (`defaultMayBeNull`:
  `x: a = null`, `x: a = [y][5]`), when it sees an `a?` too. (Over an enclosing
  type's `t`, `x: t = [held][5]` is an error, as for a field; `x: t = null`
  isn't.) That a function without a default can't replace one with, and which
  types holding them join, follows from the types: there is no rule for it in
  assignments or joins. An `a` fits a flexible `b?` as `b := a`, and `a?` as
  well (hm/unify.go); binding `b := a?` instead loses which of the two said
  null.
- `Coerce` wraps field values after inference; look through it
  (`FieldDecl.funDecl`) when you need the `FunDecl`.
- Effects attach to fresh function types only (`attachEffects` on
  `FunTypeNode` results and freshly built signatures); never `SetEffect` a
  shared type — use `WithEffect` for a copy.

## Variance of generic types

`Type.variances` is what the rest of the checker reads (`hm.VarianceAt`; nil
is invariant), whether a parameter was marked or its variance inferred.
`variance.go` says which positions a type's members use its parameters in
(`walkVarianceAt`), and checks marks against them; `variance_infer.go` infers
the unmarked from the same walk. Add a position there once, for both. `=a` is a
mark with nothing to check: `TypeParam.Marked` tells it from an unmarked
parameter (`Type.declaresVariance`), which is inferred and may be invariant too.

- Evidence is the declaration's only (fields, block fields, implemented
  interfaces, union members, an interface's members), never a use of the
  type. An object's own methods aren't evidence: they can't be replaced.
- A group's types are settled together, in a fixpoint from "uses none of its
  parameters", so declaration, file and import order don't matter
  (`settleVariances`). Uses only accumulate; keep it monotone.
- **Variances are published once.** Until then a type is invariant, which is
  sound for any type: `written` types settle right after type names, before
  any signature is checked; the rest (initializer-typed fields, types naming
  ones in their body) once signatures are declared, before any body. Whatever
  checks something earlier that depends on variance has to be put off
  (`varianceInference.checks`), not decided on the provisional answer.
- A declaration that turns out other than its variance assumed (a weak field
  pinned by the body) is an error in `checkDeclaredVariance`, not a new
  variance: code has relied on the old one.
- `settleArgs` (call_args.go) first solves a call taking generic arguments as
  exact, and only then widens, so that a covariant `Box[Cat!]` beside a `Cat!`
  doesn't lose precision to a join. Arguments sharing no variable are settled
  apart (`groupArgs`), and `tighten` takes back what widening more than one
  variable needn't have lost.
- A `T!` for an `a!` leaves open whether `a` may be null, and is bound as the
  `T!` unless something says it may be (`hm.PreferNonNull`, applied to what each
  argument says and whenever it is fitted). It only picks between a `T` and a
  `T!`, never the `T`; a variable bound to another variable is left for others,
  or for its caller, to decide. What a *declaration* promises of a bare `a`
  beside an `a!` is a separate rule (`hm.NonNullVars`).
- A callee may hold weak variables: a saved function's, or those of a method's
  receiver. No argument commits those (`assignableForValueUncommitted`): they
  are settled like the callee's flexible ones, then committed once
  (`hm.CommitWeak`), or the first argument written would decide them. Until
  then an argument's check isn't final, since inferring a later one may bind
  them (`add(x: 3, xs: add([], "s"))`): `argFit.recheck` runs it again.
- The type expected of a call pins its callee's weak variables too, but only
  where nothing else would do (`variesIn`), and commits them with the arguments
  (`callPin.commit`). In a position that varies it only says what may be null
  (`callPin.nullable`, `keepNullable`): pinning there would make a saved
  function that gave a Cat to a `[Pet!]!` one of Pets for every later call. Go
  by where the type expected lets a null be (`hm.TakenAsNull`), not by what the
  variable is bound to: an `a!` binds a nullable `a` to an `Int!` too. A
  covariant handler says nothing of a weak variable, as adding one mustn't
  change what the code it handles gives.
- What is expected of a result may leave open whether a variable it pins may be
  null (`Cell[Int!]` for a `Cell[a!]`) where an event says (`Exact[Int]` for an
  `Exact[a]`), or the other way around. So `callPin.expect` only collects
  (`callPin.open`), and `callPin.settle` prefers non-null once it has seen both.
  An event saying what a variable left to the arguments is gets settled with
  them (`callPin.emitFits`), not checked after. It has to fit as a whole, but only
  says what `expect` found it to (`emitWant.said`): the `k` of a `Put[=k, +v]`,
  not the `v`. Known gaps: a type expected as an interface or union doesn't line
  up with the result (`hm.TakenAsNull`); a callee taking blocks keeps open
  variables nullable, as its block is only checked once; a contravariant event
  that takes no nulls says nothing (a `Logger[Pet!]` for a `Logger[a]` given a
  Cat is refused); and an event an argument doesn't fit doesn't have it inferred
  again (`reinferMisfits`), as another argument would.
- A call's blocks come after its arguments: each is checked once, against what
  those settled on, and only decides variables that none of them did. One that
  needs a wider type is an error, with the argument to pass as one
  (`argSettlement.explainBlock`). Don't check a block again with other types to
  make it fit: calls nest in each other's blocks, so that multiplies the work
  per level, and all that inferring a block leaves outside its AST would have to
  be undone. `TestCallBlocksAreCheckedOnce` counts. (`inferFunctionType` does
  check a call again without the type expected of it when that doesn't fit.)
- A generic union takes a value its member of the same type takes, for the
  union's arguments (`Type.MemberLike`, `hm.SumType`): how the union varies, or
  `=a` on it, only relates its own instances. What a call's argument says of a
  variable goes by the member too (`asMembers`).

## List and Map

`List` and `Map` are generic origins like a declared one, and `[Int!]` is an
instance (`collections.go`). Resolution, substitution, member schemes, variance,
settling, selection and tooling treat them as any instance; add behavior there,
not a switch on lists.

- Their kind is `CollectionKind`, so code asking for an object, interface, union
  or scalar isn't handed one. Code matching any `*Type` is: test `ListElem` /
  `MapElem` (or `isCollection`) first where a list isn't meant.
- What is intrinsic: values (`ListValue`, `MapValue`, which record the type they
  hold, also when empty), method bodies, literals, indexing, operators and
  codecs. Method signatures, docs and examples aren't: they are declared in
  `prelude/collections/*.dang`, and `collection_methods.go` binds each to its
  body in Go. What a method asks of its receiver is the extension it is declared
  in, checked as any extension's is, by `requireArgs`.
- Those declarations load on their own `sync.Once` (`loadCollections`), which
  whatever reads the registry's methods calls first: inferring the prelude looks
  methods up, so it can't be what declares them. Nothing under that `Once` may
  look a method up or infer a body.
- They belong to no program, so they are `processWide`: their instances aren't
  interned, as every program would share one table, and its lock, for the types
  they make most. Compare instances with `Eq`, never by pointer. Mark any other
  process-wide generic origin the same way.
  `TestProcessWideGenericsRetainNoArguments` checks that none has a table, and
  that they keep no program's types.
- Any other origin interns its instances weakly (`instanceTable`): two uses with
  equal arguments are one `*Type` while anything holds it, and a cached std
  module doesn't keep the types of the programs built with it. An instance only
  looked up may be collected at once, and its address used again: a key made of
  a type's address (`descKey`) is good only while its owner holds the type
  (`jsGen.descTypes`). A map keyed by the `*Type` itself does hold it.
- `GraphQLListType` is another type, a list of objects not selected from yet.
- Their names resolve as any builtin type's: a declaration shadows them, an
  unqualified import never does. `bareGenericTypeError` says how to write an
  import's own `Map`.
- What a list holds says what a type variable is as a `Box`'s argument does
  (`hm.NonNullVars`), even beside an `a!`. A list result isn't pinned by the type
  expected of a call, though (`typeArgVars`): `[a]!` fits a wider list as it is.

## Type extensions

`extend.go` has the model of `extend type`. An `ExtendDecl` is linked to its
type (`linkExtensions`) once a group's types are declared by name and before any
signature is, so file and declaration order don't matter. Its members are the
type's, in its own file's scope.

- One of all the type's instances declares its members on the type, as its body
  does. Everything that reads the type's members finds them.
- One of some instances (`Bag[a: Ordered!]`, `Bag[Pet!]`) keeps its members on a
  frame of their own. `SchemeOf` never finds them, so code that reads a type's
  members without a receiver in hand (interface checks, structural fits)
  can't take one for a member every value has. Where there is a receiver, ask
  `conditionalMember`, which checks it; list them with
  `Type.ConditionalMembers`.
- Whether a receiver has a member is decided by its static type alone. A
  requirement on a type still unknown narrows it, like a bound does.
- An object holds all of its type's members at runtime. Nothing is checked again
  there, so a path that reads a member without the checker having looked it up
  on that receiver's type is a hole.
- `ConstructorFunction.ObjectBodyForms` is all that makes an object, extensions
  included. Dagger's SDK evaluates it to rebuild a receiver, and lists a type's
  functions from its `*FieldDecl`s. A member from another file keeps that file's
  scope there (`FieldDecl.home`), and conditional members are one form of another
  kind, so as not to be listed.
- Advice on declaring a type variable comes from `declareIt`, which keeps what its
  declaration asks for already, `!` included.
- `[a!]` on a type or function parameter is the same `paramRequirement`
  (`Type.paramNonNull`). In the body the written `a` is a non-null rigid
  variable, and `a?` its nullable form.

## Runtime type arguments (generic bodies)

A generic body is checked once, with rigid variables; each call runs it with
`evalFrame.typeArgs` saying what they are (`runtimeType`), so the lists it
builds record the call's types and an empty sum has the right zero. Those
types are always **the checker's, never read off the values passed**, and
**nothing about them is kept on `hm` types**: types are compared, merged,
interned and rebuilt without regard for annotations, so evidence stored there
is dropped or shared by accident. `runtime_types.go` has the model:

- **A call** keeps its checked signature (`callSite.checked`, set by
  `recordCall`). `specializeCallable` reads the callee's variables off it.
- **A handoff** of a value that is or holds functions keeps the two types
  the check related, under the substitution the whole check settled on
  (`Coerce.handoff`, set by `handsOff`: arguments, assignments, annotated
  bindings, returns, `::`; `mergeHandoff` for an `if`'s branches, a `case`'s
  arms, a list's or map's elements and the right side of a list `+` / `+=`).
  A new place a function value changes type without a `Coerce` should keep
  one of these.
- **An implementation** keeps each method as its declaration fitted it to
  the interface (`Type.methodsFor`, from `solveImplementation`). A structural
  one is fitted by the same function the first time a method is read through
  the interface (`Type.implementedAs`), from the two declarations alone.

A function value carries a `fnView`: the signature of the slot it is typed
as, and its declaration's variables in terms of that signature's. Every step
above is `fnView.retype(from, to)`: the variables of the signature it has are
read off `from` with `hm.MatchOccurrences` (one-way: `from` was made from that
signature by substitution, so nothing is solved), composed, and `to` becomes
the signature. `callTypeArgs` turns the view into the frame's type arguments.
Invariant: **the static type of an expression is an instance of the view's
signature of any function value it evaluates to**; a step that only *fits*
(function subtyping, an interface) should be a recorded step.

A site that keeps nothing (`rescue`'s alternatives, a block's result, a
`break` value) doesn't guess: `readInstance` notices that `from` is no
instance of the signature (a variable reads two types, two bare occurrences
of it read `String!` and `String`, or the shapes differ where the signature
has one), and `fitInstance` asks the question a recorded
handoff answers, `hm.Assignable` of the function's type against the type it
is used as, when the function is first used that way. Readings that
disagree are never an answer in themselves: recording the step at the site
(as the list `+` does) is still better, since it costs nothing at runtime.
Nullability is part of a reading: a bare `a` reads all of what the variable
is, an `a!` only its type, so what the variable is comes from a bare
occurrence when there is one, never from whichever parameter came first.

Things that follow, and are easy to get wrong:

- An object keeps no interface adapter. A method read through an interface
  is fitted at the selection, from the receiver's static type
  (`Select.receiverType`, `throughInterface`), so the route a value took to
  that type can't matter. Don't cache a fit on a value.
- Receiver type arguments (`withReceiverType`) go only to a method being
  bound to that receiver (`isOwnMethod`), never to a delegate already bound
  to another object that the slot happens to hold.
- `checkedType` resolves only *rigid* variables through the frame: a frame
  also has the function's variables as written (for its return type), and
  a nested generic declaration's signature uses the same letters.
- A slot whose type has flexible variables (a generic function declared in a
  body; not a method or block field, neither of which can be one) is called at
  types each call picks, so `Reassignment.Infer` checks the assigned
  function against it with those variables rigid. A function whose type has
  weak variables (a local's, a call's result) is one function of one type,
  made once: it is refused there (`checkOneTypeFn`), not fitted by binding
  its unknowns to the slot's stand-ins, which would run it with a type no
  call decided.
- A `case` pattern naming a body variable (`[Box[a]!]!`) is resolved like
  the lists the body builds (`CaseClause.matches`). A call that leaves the
  variable open (`passed([])`, `passed([Box(null)])`) leaves a variable in
  the pattern, which no recorded type compares with. Where the clause isn't
  `byInstance`, `recordedFits` then goes by origin and elements, as it does
  for concrete arguments, on the same warrant (`checkPatternArgsDetermined`
  found the operand's type to say the pattern's arguments). Don't special-case
  patterns that still hold variables there: taking such a list for no match
  sent it to `else`, or to whichever arm of an exhaustive case an empty list
  fit first.
- A builtin method learns its result type for the call from `Args.result`
  (the selection's checked type under the frame, or the receiver view's), set
  through `BuiltinFunction.callOn`: `sum`'s zero is of that type. What a method
  asks of its receiver is `paramRequirement`, never its name.

An undecided `Numeric` variable is refused statically (`numeric.go`,
`checkNumericCalls`): a body's independence of it counts only for a call
that names the declaration directly (`numberIndependent`, cleared by any
write to the binding), never for a method, a function value or an
implementation behind an interface.

### The instance an object was made as

`Object.inst` is the instance (`Box[Cat!]`) an object of a generic type was
made as (`instances.go` has the model); `Object.Mod` stays the origin. It is
bookkeeping, not part of the value: equality, encodings and printing must not
read it, and it is fixed once the object is shared.

- **Set** by `ConstructorFunction.Call` from the constructor's view, so any
  route to a constructor (name, function value, block field, decode) has it.
  A host says it by giving `NewObject` the instance (`Box[Int!]`). Nil means
  nobody said (a host gave the bare generic type, the call decided nothing).
  Never fill it in from field values.
- **Kept** by anything that only passes, widens or copies the object.
- **Changed** by a field write only, to the writer's static type
  (`pathWriter`'s `on`, `DynamicScope.writtenAs` for `self`): the new field
  was checked against that type, not the narrower one the object had.
- **Read** by an arm marked `CaseClause.byInstance`. The checker sets the
  mark where `checkPatternArgsDetermined` says that the origin alone won't do.
  Unmarked arms match by origin as ever, so a value without an instance only
  matters to marked ones; `Case.onlyArmByOrigin` is the way out where a
  covered case has one arm that it could be for. A backend whose objects don't
  carry an instance must refuse marked clauses. `handle` never marks: a row
  and a handler are keyed by type constructor.
- Bare patterns (`Box! =>`) still go through `inferPatternArgs` and the same
  check, and are errors where it fails.
- `withReceiverType` runs a method with what an interface shows of a parameter
  only if the object is of that instance too (`Type.bodyArg`), and with the
  object's own argument otherwise: a wider type for an invariant parameter, or
  the lost nullability of `implements Listener[a?]` (or `[a!]`), would have the
  body write or construct an instance the value isn't. A covariant parameter is
  widened to what the interface shows, but one shown through `a!` stays non-null
  if the object's own argument is (`shownArg.maybeNonNull`): a `Text[Int!]`
  typed as a `Msg[Int!]` was never widened. The clause alone doesn't prove `a`
  non-null.
  `FunctionValue.seenArgs`/`asSeen` then give a list or map it *returns* the
  type the caller sees, as a typed boundary would. Lists it makes on the way or
  puts in an object keep the object's own type arguments, so a `case` on one
  can take a narrower arm than the interface shows.
- Both `a?` and `a!` in an implements clause hide whether `a` is nullable
  (`eitherNullability`); only a parameter declared `a!` settles it.

## Types that capture type variables

A type declared where rigid variables are in scope (in a generic function's
body, or a generic type's body or methods) *captures* all of them
(`Type.captured`, stamped by `declareLocalType`; `captures.go` has the
model): it is a different type for each choice of them, but its name doesn't
say so, so substitution and comparison can't tell one call's from another's.
Enums capture nothing. Capture is by scope, never by what the members
mention: methods close over the call regardless, and an unannotated field's
type isn't known when the question is asked.

Values don't say which call made them (nor does `Object.inst`, which has type
arguments alone), so a value of a capturing type is kept with its choice of
variables statically:

- `hm.CommitWeak` refuses to pin a binding's weak variable to a type holding
  one that captures a variable out of the binding's scope (`hm.Capturing`,
  `hm.Captured` walks a type for them), as it refuses the variable itself.
  A generic type's own fields and `new()` parameters are read for each
  instance's arguments, which reaches what a type mentions but not what it
  captures: their cells are marked `ReadPerInstance` (`FieldDecl.fieldOf`,
  set by `ObjectDecl.markFields`) and hold no type capturing the type's
  parameters.
- `Type.instScheme` gives a member no type where it is read through an
  instance for other arguments than the origin's own parameters and its
  type holds one capturing them (a method taking or returning a type
  declared in the generic type's body, or that type's constructor): it reads
  as a `foreignMemberType`, which fits nothing, and `Symbol.Infer` /
  `Select.infer` report it (`foreignMemberError`). Read through `Box[t]` in
  Box's own code, it is as declared.
- `checkPatternCaptures` refuses a `case`/`rescue` type pattern whose type
  captures a variable that an operand option it may match doesn't (an
  interface declared outside the function), next to
  `checkPatternArgsDetermined`.
- `structuralMismatch` refuses an interface, as `have`, for an interface
  that captures more: its values may be of a type made for another choice.

A new way for a value to change static type (a new pattern form, a new
subtyping rule) must keep a capturing type from being reached through a type
that captures less. A new place that fixes an unknown type outside
`hm.CommitWeak` must make the same check.

None of that covers state the runtime keeps **once per declared `*Type`**: a
type's statics (`SetStatics`) and a scalar's methods and `new()` hook
(`SetScalarMethods`, `SetScalarHook`). A type declared in a generic type's
body or methods is declared again by every instance and call, so the latest
evaluation overwrites what the others read, and between a `Host[Int!]` and a
`Host[String!]` that is a value of the wrong type with nothing having left
its instance. Until that state is kept per evaluation, `sharedStateError`
(captures.go) refuses a `self { }` block on a type, and any body on a scalar,
declared where a generic *type's* parameter is in scope (`rigidVar.ofType`,
set by `withTypeDeclParams`; the type's own statics are out of that scope).
It is reported at the end of `ObjectDecl.Infer` / `ScalarDecl.Infer`, after
the members are typed, so code reading them isn't in error too. Generic
functions' local types have the same fault and are deliberately left alone:
they were accepted before generic types existed. Remove the refusal when the
runtime repair lands, not before.

## Subtyping via `Supertypes` and `hm.Assignable`

`Type.Eq` is plain equality: named types compare by pointer, anonymous
records structurally — and only against other anonymous records (or a
GraphQL input object, which is plain data). A record of a named type's
shape is *not* that type. A record literal whose expected type is an input
(`ObjectLiteral.expectedInput`) is typed as that input instead: each field
checked against the input's (`FieldDecl.ContextInferredType`), required
fields required, the rest absent, as the constructor's arguments are.
Subtyping lives in `hm.Assignable` (`hm/unify.go`): after `Eq` fails it
walks `have.Supertypes()`, which for an object returns the interfaces it
implements and the unions it belongs to (and for an interface, its parent
interfaces). So a `User` passes where a
`Node` is expected, never the reverse. When adding a subtyping
relationship, the *more specific* type lists the more general one among its
`Supertypes()`.

Interfaces declared in Dang are also **structural** (`structural.go`): after
the supertypes, `hm.assignable` asks a want that is an `hm.StructuralType`
(`*Type.SatisfiedBy`, which says no unless it's an interface with no
`SourceSchema`) whether have has its shape. hm threads the pairs it is
assuming (`assumptions`, on the stack of one check, so concurrent checks
never share them) through the parts, so recursive shapes are coinductive.
The check is a question, never a constraint: `fitsOwn` refuses an answer
that binds anything but the field's own freshened variables (the
interface's are skolemized), and hm drops the substitution. Static pattern
checks (`moduleFits`, `resolveInterfaceTypePattern`) and runtime matching
(`matchesType`) go through `satisfies`, i.e. `hm.IsSubtypeOf`, so they
agree with inference. A union satisfies when each member does — asked
directly, never through the member's `Supertypes()`, which lead back to the
union the check is assuming. Schema interfaces stay nominal.

Function types are checked by `assignableFunction`: contravariant in the
argument record and the block, covariant in the result, without value-level
coercions, and every pair rechecked under the composed substitution (a
variable bound on both sides of the arrow must fit both). Parameter names
are part of a function type: records unify component-wise only when their
keys match in order (`hm.Labelled`, `RecordType.SameLabels`), because calls
may name arguments and arguments bind by name (a positional argument binds
by the name inference resolved against the callee's static type). A block
takes on the names of the signature it's passed for (`BlockArg`
`ExpectedParamNames`, bound to its own names through
`FunctionValue.LocalArgs`). So does a function value (`&fn`, a constructor,
a method ref) handed to a call argument or assigned where a function type
of as many parameters is expected (`assignableFnValue` in fn_relabel.go):
its type is relabeled with the expected names by position (`relabelFn`)
before the strict check, and the handoff's `Coerce.Relabel` renames it at
runtime (`relabelValue`: a `FunctionValue` gets new `Args` with its own as
`LocalArgs`; any other callable is wrapped in `relabeledCallable`). Blocks
and function values share one name rule (`crossedParam`,
`crossedParamError`): a name the slot has must be in its place. The JS
backend passes arguments positionally, so it needs nothing. Interface
conformance stays name-based.

A type's *name* used as a value is typed as its meta-type
(`Type.MetaType()`, `typeNameValueType`/`enumNamespaceType`), never as an
instance: interfaces, unions and custom scalars without `new()` (whose meta
holds their statics), and enums (whose meta holds copies of their values
and `values`; an enum value itself has no members). The meta-type prints as
the type's name, so diagnostics say which is meant; completion/hover look
through it with `InstanceType()`. Create meta-types while the declaring
scope is private to one goroutine; at eval use `namespaceModuleOf`, which
never creates one.

Runtime value equality must **not** route through `Type.Eq`.
`comparison.objects` (`ast.go`, behind `valuesEqual`'s `*Object` case, used by
`==`/`case`/`contains`/`uniq`) instead gates on the module directly: both
anonymous → structural `AsRecord().Eq`; either named → **pointer** comparison
of the `*Type`s. That keeps `==` commutative (a named-vs-anonymous compare can't
flip on operand order) and nominal (distinct `*Type`s, even same-named ones
from different namespaces, never match). It then compares stored data fields via
`lookupValue` **without forcing** — pending initializers and computed `{ }`
members (function-typed in the module) are skipped, so the comparison stays pure
(no `ctx`, no I/O, no error path). See issue #150. A pair of objects already met
in the same comparison counts as equal, so namespaces that hold themselves
(`self { let xs = [self] }`) compare without recursing forever.

## Scalar bodies and the Dang-source prelude

Scalar declarations may carry a body (`scalar Path { new(...) {...} ... }`,
`ScalarDecl` in `fields.go`). Non-obvious invariants:

- **Receiver is a value, not a scope.** A `ScalarValue` is not a
  `ValueScope`, so scalar methods dispatch through `BoundScalarMethod`
  (eval.go), which `EnterSelf`s the raw value into a **fresh** cell on a
  scope derived from the method's closure. Never `MutateSelf` a scope
  derived from a scalar method's closure — for prelude scalars that closure
  is process-shared. The naked-self-call seam in `FunctionValue.Call` has a
  `ScalarValue` arm that re-dispatches bare sibling calls for this reason.
- **The `new()` hook is deliberately `IsDynamic=false`**: the naked-self
  redirect keys on the *caller's* dynamic scope, so a dynamic hook invoked
  inside an object method would rebind to that object. Methods, by
  contrast, are forced `IsDynamic=true` in `ScalarDecl.Eval` so bare
  sibling calls redirect.
- **Hook runs at materialization** (`materializeStringValue` /
  `materializeDecoded`), stored on the `*Type` (`SetScalarHook`) — written
  once at `ScalarDecl.Eval`, frozen after. A builtin scalar's Go-native hook
  (`SetGoScalarHook`: `Regexp`, `JSON`, `YAML`, `TOML`) runs at the same
  boundaries.
- **Scalar → scalar only in an explicit cast.** `hm.Coercible` accepts
  String ↔ custom scalar, and is used at value handoffs too
  (`assignableForValue`), so it must not accept one custom scalar from
  another. `TypeHint.Infer` alone falls back to `scalarCastable` and marks
  its `Coerce` with `ConvertScalars`, whose `convertScalars` turns each
  `ScalarValue` of another scalar into the target's through the target's hook
  (keeping the text, and `Encoded`, when it has none). A hint may be inferred
  more than once (an unannotated field), so it decides the cast from the
  expression under its own `Coerce` every time.
- **Literals are checked statically; computed strings at runtime.**
  `checkLiterals` (call args, typed slots, `::`, `==`/`!=`, `case` value
  patterns) rejects a string literal — quoted, or a template with no
  interpolations (`literalText`) — that an enum doesn't name or a builtin
  scalar's Go-native hook rejects (a pure function of the text; a Dang
  `new()` is never run at inference). A computed string converts at runtime
  and raises when the target rejects it, in every one of those places alike.

The **Dang-source prelude** (`pkg/dang/prelude/*.dang`, loader in
`prelude.go`) parses/infers/evals once via `sync.Once`, lazily on first
scope construction — NOT at `init()`. Its `FileBlock` must be `Inline`
(declarations land in the chain scope, not a clone). Everything it produces
is frozen and shared process-wide like `Prelude`; tests that stub the
builtin registry must `loadPrelude()` first or the prelude will infer
against an empty registry. Prelude-raised errors render embedded source via
`preludeSource` in `uncaught.go`.

## When adding a new type-like declaration

Checklist:

1. AST node in `pkg/dang/slots.go` (or sibling), with `InferredTypeHolder`.
2. Grammar in `pkg/dang/dang.peg`; run `go generate ./pkg/dang/`. Names go
   through `Id` / `ReservedName` (see "Names" in the `testing` skill).
3. `classifyForms()` case in `pkg/dang/block.go` → `Types`.
4. `Hoist` with the pass 0 / pass 1 split.
5. `ModuleKind` constant in `pkg/dang/env.go` if it's a distinct kind.
6. Formatter case in `pkg/dang/format.go`, writing names with `f.ident` /
   `f.fieldName`, never raw.
7. Editor syntaxes — see the `editor-syntaxes` skill for the three files
   that need keyword updates, and the `language-versions` skill's "adding a
   keyword" checklist for the grammar side.

If a grammar change removes, respells or changes the meaning of existing
syntax, old code must keep parsing behind a version gate — see the
`language-versions` skill.
