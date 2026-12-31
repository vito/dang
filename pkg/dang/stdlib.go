package dang

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/vito/dang/v2/pkg/hm"
	"github.com/vito/dang/v2/pkg/ioctx"
)

// registerStdlib registers all standard library builtins
// This is called from init() in env.go after type definitions are set up
func registerStdlib() {
	registerRandomAndUUID()
	registerCodecs()
	registerGraphQL()
	registerAssert()
	registerRegexp()
	registerTime()

	// print function: print(value: a) -> Null
	Builtin("print").
		Doc("prints a value to stdout").
		Example(`print("hello, world")`).
		Params("value", TypeVar('a')).
		Returns(Nullable(TypeVar('n'))).
		Impl(func(ctx context.Context, args Args) (Value, error) {
			val, _ := args.Get("value")
			writer := ioctx.StdoutFromContext(ctx)
			_, _ = fmt.Fprintln(writer, Display(val))
			return NullValue{}, nil
		})

	// loop function: loop { ... } -> r
	//
	// Repeatedly calls the block forever; the only normal exit is a break
	// (or return/raise) unwinding out of the block, so the call's result is
	// the break value. The declared return type is a bare type variable that
	// only ever materializes through mergeCallBreakTypes.
	Builtin("loop").
		Doc("repeatedly calls the block until it exits via break").
		Example(`loop { break 42 }`).
		Block(hm.NewFnType(NewRecordType(""), TypeVar('a'))).
		DiscardsBlock().
		Returns(TypeVar('r')).
		Impl(func(ctx context.Context, args Args) (Value, error) {
			if args.Block == nil {
				return nil, fmt.Errorf("loop requires a block argument")
			}
			fn := *args.Block

			for {
				// Check for cancellation between iterations so a loop that
				// never touches the network (no sleep, no GraphQL) can still
				// be stopped by a failing `{{ }}` sibling, a lost race, or a
				// timeout.
				if ctx.Err() != nil {
					return nil, context.Cause(ctx)
				}
				if _, err := callFunc(ctx, fn); err != nil {
					return nil, err
				}
			}
		})

	// toString function: toString(value: b) -> String!
	Builtin("toString").
		Doc("converts a value to a string: strings, enum values, and custom scalar values as-is, other values as the Dang literal they would be written as (nested strings quoted, records as {{a: 1}}, objects as a call to their type, Point(x: 1, y: 2))").
		Example(`toString(["a": [1, 2]])`).
		Params("value", TypeVar('b')).
		Returns(NonNull(StringType)).
		Impl(func(ctx context.Context, args Args) (Value, error) {
			val, _ := args.Get("value")
			return StringValue{Val: Display(val)}, nil
		})

	// String.split method: split(separator: String!, limit: Int = 0) -> [String!]!
	Method(StringType, "split").
		Doc("splits a string by separator").
		Example(`"a,b,c".split(",")`).
		Params(
			"separator", NonNull(StringType),
			"limit", IntType, IntValue{Val: 0},
		).
		Returns(NonNull(ListOf(NonNull(StringType)))).
		Impl(func(ctx context.Context, self Value, args Args) (Value, error) {
			str := self.(StringValue).Val
			sep := args.GetString("separator")
			limit := args.GetInt("limit")

			var parts []string
			if sep == "" {
				// Split every character
				for _, ch := range str {
					parts = append(parts, string(ch))
				}
				// Apply limit if specified
				if limit > 0 && len(parts) >= limit {
					remaining := strings.Join(parts[limit-1:], "")
					parts = append(parts[:limit-1], remaining)
				}
			} else {
				if limit > 0 {
					parts = strings.SplitN(str, sep, limit)
				} else {
					parts = strings.Split(str, sep)
				}
			}

			// Use ToValue helper for conversion
			return ToValue(parts)
		})

	// String.toUpper method: toUpper() -> String!
	Method(StringType, "toUpper").
		Doc("converts a string to uppercase").
		Example(`"hello".toUpper`).
		Returns(NonNull(StringType)).
		Impl(func(ctx context.Context, self Value, args Args) (Value, error) {
			str := self.(StringValue).Val
			return ToValue(strings.ToUpper(str))
		})

	// String.toLower method: toLower() -> String!
	Method(StringType, "toLower").
		Doc("converts a string to lowercase").
		Example(`"HELLO".toLower`).
		Returns(NonNull(StringType)).
		Impl(func(ctx context.Context, self Value, args Args) (Value, error) {
			str := self.(StringValue).Val
			return ToValue(strings.ToLower(str))
		})

	Method(StringType, "bytes").
		Doc("returns the string's raw bytes as integers from 0 to 255; valid text uses UTF-8, and invalid UTF-8 bytes are preserved").
		Example(`"café".bytes`).
		Returns(NonNull(ListOf(NonNull(IntType)))).
		Impl(func(ctx context.Context, self Value, args Args) (Value, error) {
			str := self.(StringValue).Val
			bytes := make([]int, len(str))
			for i := range len(str) {
				bytes[i] = int(str[i])
			}
			return ToValue(bytes)
		})

	StaticMethod(StringType, "fromBytes").
		Doc("constructs a string from raw bytes, preserving them exactly, including invalid UTF-8; raises if any integer is outside 0 to 255").
		Example(`String.fromBytes([99, 97, 102, 195, 169])`).
		Params("bytes", NonNull(ListOf(NonNull(IntType)))).
		Returns(NonNull(StringType)).
		Impl(func(ctx context.Context, args Args) (Value, error) {
			values := args.GetList("bytes")
			bytes := make([]byte, len(values))
			for i, value := range values {
				n := value.(IntValue).Val
				if n < 0 || n > 255 {
					return nil, fmt.Errorf("fromBytes: byte at index %d must be between 0 and 255, got %d", i, n)
				}
				bytes[i] = byte(n)
			}
			return ToValue(string(bytes))
		})

	// Int.range static: range(from: Int!, to: Int!) -> [Int!]!
	//
	// Half-open, like Random.int's min and max, so Int.range(0, xs.length)
	// is xs's indexes and Int.range(0, n) has n elements.
	StaticMethod(IntType, "range").
		Doc("returns the integers from `from` up to but not including `to`, in order; empty when `to` is not greater than `from`. `Int.range(0, n).map { i => ... }` repeats something n times").
		Example(`Int.range(1, 5)`).
		Params(
			"from", NonNull(IntType),
			"to", NonNull(IntType),
		).
		Returns(NonNull(ListOf(NonNull(IntType)))).
		Impl(func(ctx context.Context, args Args) (Value, error) {
			from, to := args.GetInt("from"), args.GetInt("to")
			// (Preallocating at most so much: to - from may be huge.)
			elems := make([]Value, 0, min(max(to-from, 0), 1<<16))
			for i := from; i < to; i++ {
				elems = append(elems, IntValue{Val: i})
			}
			return ListValue{Elements: elems, ElemType: NonNull(IntType)}, nil
		})

	// String.toBase64 method: toBase64() -> String!
	Method(StringType, "toBase64").
		Doc("encodes the string's bytes as a standard (padded) base64 string").
		Example(`"hello".toBase64`).
		Returns(NonNull(StringType)).
		Impl(func(ctx context.Context, self Value, args Args) (Value, error) {
			str := self.(StringValue).Val
			return ToValue(base64.StdEncoding.EncodeToString([]byte(str)))
		})

	// String.fromBase64 method: fromBase64() -> String!
	Method(StringType, "fromBase64").
		Doc("decodes a standard (padded) base64 string, returning the decoded bytes as a string").
		Example(`"aGVsbG8=".fromBase64`).
		Returns(NonNull(StringType)).
		Impl(func(ctx context.Context, self Value, args Args) (Value, error) {
			str := self.(StringValue).Val
			decoded, err := base64.StdEncoding.DecodeString(str)
			if err != nil {
				return nil, fmt.Errorf("fromBase64: %w", err)
			}
			return ToValue(string(decoded))
		})

	// String.toInt method: toInt(base: Int = 10) -> Int!
	Method(StringType, "toInt").
		Doc("parses the string as an integer in the given base (2 to 36, default 10), with an optional leading + or -. Raises if the string isn't a valid integer in that base or doesn't fit in an Int.").
		Example(`"ff".toInt(base: 16)`).
		Params("base", IntType, IntValue{Val: 10}).
		Returns(NonNull(IntType)).
		Impl(func(ctx context.Context, self Value, args Args) (Value, error) {
			str := self.(StringValue).Val
			base := args.GetInt("base")
			if base < 2 || base > 36 {
				return nil, fmt.Errorf("toInt: base must be between 2 and 36, got %d", base)
			}
			n, err := strconv.ParseInt(str, base, strconv.IntSize)
			if err != nil {
				if errors.Is(err, strconv.ErrRange) {
					return nil, fmt.Errorf("toInt: %q is out of range for Int", str)
				}
				return nil, fmt.Errorf("toInt: %q is not a base-%d integer", str, base)
			}
			return IntValue{Val: int(n)}, nil
		})

	// String.trimPrefix method: trimPrefix(prefix: String!) -> String!
	Method(StringType, "trimPrefix").
		Doc("removes the specified prefix from the string if present").
		Example(`"v1.2.3".trimPrefix("v")`).
		Params("prefix", NonNull(StringType)).
		Returns(NonNull(StringType)).
		Impl(func(ctx context.Context, self Value, args Args) (Value, error) {
			str := self.(StringValue).Val
			prefix := args.GetString("prefix")
			return ToValue(strings.TrimPrefix(str, prefix))
		})

	// String.trimSuffix method: trimSuffix(suffix: String!) -> String!
	Method(StringType, "trimSuffix").
		Doc("removes the specified suffix from the string if present").
		Example(`"report.txt".trimSuffix(".txt")`).
		Params("suffix", NonNull(StringType)).
		Returns(NonNull(StringType)).
		Impl(func(ctx context.Context, self Value, args Args) (Value, error) {
			str := self.(StringValue).Val
			suffix := args.GetString("suffix")
			return ToValue(strings.TrimSuffix(str, suffix))
		})

	// String.trimSpace method: trimSpace() -> String!
	Method(StringType, "trimSpace").
		Doc("removes all leading and trailing whitespace from the string").
		Example(`"  hi  ".trimSpace`).
		Returns(NonNull(StringType)).
		Impl(func(ctx context.Context, self Value, args Args) (Value, error) {
			str := self.(StringValue).Val
			return ToValue(strings.TrimSpace(str))
		})

	// String.trim method: trim(cutset: String!) -> String!
	Method(StringType, "trim").
		Doc("removes all leading and trailing characters in cutset from the string").
		Example(`"__hi__".trim("_")`).
		Params("cutset", NonNull(StringType)).
		Returns(NonNull(StringType)).
		Impl(func(ctx context.Context, self Value, args Args) (Value, error) {
			str := self.(StringValue).Val
			cutset := args.GetString("cutset")
			return ToValue(strings.Trim(str, cutset))
		})

	// String.trimLeft method: trimLeft(cutset: String!) -> String!
	Method(StringType, "trimLeft").
		Doc("removes all leading characters in cutset from the string").
		Example(`"__hi__".trimLeft("_")`).
		Params("cutset", NonNull(StringType)).
		Returns(NonNull(StringType)).
		Impl(func(ctx context.Context, self Value, args Args) (Value, error) {
			str := self.(StringValue).Val
			cutset := args.GetString("cutset")
			return ToValue(strings.TrimLeft(str, cutset))
		})

	// String.trimRight method: trimRight(cutset: String!) -> String!
	Method(StringType, "trimRight").
		Doc("removes all trailing characters in cutset from the string").
		Example(`"__hi__".trimRight("_")`).
		Params("cutset", NonNull(StringType)).
		Returns(NonNull(StringType)).
		Impl(func(ctx context.Context, self Value, args Args) (Value, error) {
			str := self.(StringValue).Val
			cutset := args.GetString("cutset")
			return ToValue(strings.TrimRight(str, cutset))
		})

	// String.hasPrefix method: hasPrefix(prefix: String!) -> Boolean!
	Method(StringType, "hasPrefix").
		Doc("checks if the string starts with the specified prefix").
		Example(`"dang".hasPrefix("da")`).
		Params("prefix", NonNull(StringType)).
		Returns(NonNull(BooleanType)).
		Impl(func(ctx context.Context, self Value, args Args) (Value, error) {
			str := self.(StringValue).Val
			prefix := args.GetString("prefix")
			return ToValue(strings.HasPrefix(str, prefix))
		})

	// String.hasSuffix method: hasSuffix(suffix: String!) -> Boolean!
	Method(StringType, "hasSuffix").
		Doc("checks if the string ends with the specified suffix").
		Example(`"dang".hasSuffix("ng")`).
		Params("suffix", NonNull(StringType)).
		Returns(NonNull(BooleanType)).
		Impl(func(ctx context.Context, self Value, args Args) (Value, error) {
			str := self.(StringValue).Val
			suffix := args.GetString("suffix")
			return ToValue(strings.HasSuffix(str, suffix))
		})

	// String.contains method: contains(substring: String!) -> Boolean!
	Method(StringType, "contains").
		Doc("checks if the string contains the specified substring").
		Example(`"dang".contains("an")`).
		Params("substring", NonNull(StringType)).
		Returns(NonNull(BooleanType)).
		Impl(func(ctx context.Context, self Value, args Args) (Value, error) {
			str := self.(StringValue).Val
			substring := args.GetString("substring")
			return ToValue(strings.Contains(str, substring))
		})

	// String.replace method: replace(old: String!, new: String!, count: Int = -1) -> String!
	Method(StringType, "replace").
		Doc("replaces occurrences of old with new in the string. The count parameter controls how many replacements to make: -1 (default) replaces all occurrences, 1 replaces only the first, etc.").
		Example(`"a-b-c".replace("-", "_")`).
		Params(
			"old", NonNull(StringType),
			"new", NonNull(StringType),
			"count", IntType, IntValue{Val: -1},
		).
		Returns(NonNull(StringType)).
		Impl(func(ctx context.Context, self Value, args Args) (Value, error) {
			str := self.(StringValue).Val
			old := args.GetString("old")
			new := args.GetString("new")
			count := args.GetInt("count")

			result := strings.Replace(str, old, new, count)
			return ToValue(result)
		})

	// String.padRight method: padRight(width: Int!) -> String!
	// String.padRight / padLeft / center: pad(width: Int!, fill: String! = " ") -> String!
	//
	// The width counts characters (Unicode code points), like length; fill
	// is the one character padding is made of: `toString(n).padLeft(2, "0")`
	// zero-pads a number.
	for _, m := range []struct {
		name, doc, example string
		// left is how much of the padding goes on the left.
		left func(total int) int
	}{
		{"padRight", "pads the string on the right with fill (a space by default) to reach the specified width, counted in characters (Unicode code points)", `"hé".padRight(5) + "|"`, func(int) int { return 0 }},
		{"padLeft", "pads the string on the left with fill (a space by default) to reach the specified width, counted in characters (Unicode code points); `toString(7).padLeft(2, \"0\")` zero-pads a number", `toString(7).padLeft(3, "0")`, func(total int) int { return total }},
		{"center", "centers the string within the specified width, counted in characters (Unicode code points), by padding with fill (a space by default) on both sides; an odd remainder goes on the right", `"hé".center(7) + "|"`, func(total int) int { return total / 2 }},
	} {
		Method(StringType, m.name).
			Doc(m.doc).
			Example(m.example).
			Params(
				"width", NonNull(IntType),
				"fill", NonNull(StringType), StringValue{Val: " "},
			).
			Returns(NonNull(StringType)).
			Impl(func(ctx context.Context, self Value, args Args) (Value, error) {
				str := self.(StringValue).Val
				width := args.GetInt("width")
				fill := args.GetString("fill")
				if utf8.RuneCountInString(fill) != 1 {
					return nil, fmt.Errorf("%s: fill must be a single character, got %q", m.name, fill)
				}
				total := width - utf8.RuneCountInString(str)
				// Already at or past the width: as it is.
				if total <= 0 {
					return ToValue(str)
				}
				left := m.left(total)
				return ToValue(strings.Repeat(fill, left) + str + strings.Repeat(fill, total-left))
			})
	}

	// String.slice method: slice(start: Int!, end: Int = null) -> String!
	//
	// By characters (code points), like length and truncate, so a slice
	// never splits one.
	Method(StringType, "slice").
		Doc("returns the characters (Unicode code points) from start up to but not including end (the end of the string when null); a negative index counts back from the end, and indexes outside the string are clamped to it, so a slice is never an error: `\"hello\".slice(1, 3)` is \"el\", `\"hello\".slice(-3)` is \"llo\"").
		Example(`"hello world".slice(6)`).
		Params(
			"start", NonNull(IntType),
			"end", IntType, NullValue{},
		).
		Returns(NonNull(StringType)).
		Impl(func(ctx context.Context, self Value, args Args) (Value, error) {
			runes := []rune(self.(StringValue).Val)
			n := len(runes)
			clamp := func(i int) int {
				if i < 0 {
					i += n
				}
				return min(max(i, 0), n)
			}
			start := clamp(args.GetInt("start"))
			end := n
			if v, ok := args.Get("end"); ok {
				if iv, ok := v.(IntValue); ok {
					end = clamp(iv.Val)
				}
			}
			if start >= end {
				return ToValue("")
			}
			return ToValue(string(runes[start:end]))
		})

	// String.truncate method: truncate(length: Int!) -> String!
	Method(StringType, "truncate").
		Doc("truncates the string to at most the given length (in characters). If the string is already that length or shorter, it is returned unchanged. A length of zero or less yields an empty string.").
		Example(`"hello world".truncate(5)`).
		Params("length", NonNull(IntType)).
		Returns(NonNull(StringType)).
		Impl(func(ctx context.Context, self Value, args Args) (Value, error) {
			str := self.(StringValue).Val
			length := args.GetInt("length")

			// A non-positive length always yields an empty string.
			if length <= 0 {
				return ToValue("")
			}

			// Count by characters (runes) so multi-byte characters are not split.
			runes := []rune(str)
			if len(runes) <= length {
				return ToValue(str)
			}

			return ToValue(string(runes[:length]))
		})

	// String.length method: length -> Int!
	//
	// Counts Unicode code points (runes), not bytes, matching truncate, which
	// measures its length in characters too: "héllo".length is 5, and
	// s.truncate(s.length) is s.
	Method(StringType, "length").
		Doc("returns the number of characters (Unicode code points) in the string").
		Example(`"héllo".length`).
		Returns(NonNull(IntType)).
		Impl(func(ctx context.Context, self Value, args Args) (Value, error) {
			str := self.(StringValue).Val
			return IntValue{Val: utf8.RuneCountInString(str)}, nil
		})

	// String.isEmpty method: isEmpty -> Boolean!
	Method(StringType, "isEmpty").
		Doc("returns true if the string has no characters").
		Example(`"".isEmpty`).
		Returns(NonNull(BooleanType)).
		Impl(func(ctx context.Context, self Value, args Args) (Value, error) {
			str := self.(StringValue).Val
			return BoolValue{Val: str == ""}, nil
		})
}

// listNatives are the bodies of List's methods, which
// prelude/collections/list.dang declares.
func listNatives() natives {
	return natives{
		"contains": {params: []string{"element"}, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)
			element, _ := args.Get("element")

			for _, item := range list.Elements {
				if valuesEqual(item, element) {
					return BoolValue{Val: true}, nil
				}
			}
			return BoolValue{Val: false}, nil
		}},

		"indexOf": {params: []string{"element"}, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)
			element, _ := args.Get("element")

			for i, item := range list.Elements {
				if valuesEqual(item, element) {
					return IntValue{Val: i}, nil
				}
			}
			return NullValue{}, nil
		}},

		"findIndex": {block: 1, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)

			if args.Block == nil {
				return nil, fmt.Errorf("findIndex requires a block argument")
			}
			fn := *args.Block

			for i, item := range list.Elements {
				res, err := callFunc(ctx, fn, item)
				if err != nil {
					return nil, fmt.Errorf("findIndex predicate: %w", err)
				}

				boolVal, ok := res.(BoolValue)
				if !ok {
					return nil, fmt.Errorf("findIndex predicate must return Boolean!, got %T", res)
				}

				if boolVal.Val {
					return IntValue{Val: i}, nil
				}
			}

			return NullValue{}, nil
		}},

		"flatMap": {block: 2, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)

			if args.Block == nil {
				return nil, fmt.Errorf("flatMap requires a block argument")
			}
			fn := *args.Block

			// The block's declared return type is [b]!; its element type is
			// the result's.
			if _, ok := fn.Type().(*hm.FunctionType); !ok {
				return nil, fmt.Errorf("flatMap expects a function type, got %T", fn.Type())
			}
			var resultElemType hm.Type = TypeVar('b')
			if elem, ok := ListElem(fn.resultType()); ok {
				resultElemType = elem
			}

			result := []Value{}
			for i, item := range list.Elements {
				res, err := callFunc(ctx, fn, item, IntValue{i})
				if err != nil {
					return nil, fmt.Errorf("flatMap function: %w", err)
				}
				sub, ok := res.(ListValue)
				if !ok {
					return nil, fmt.Errorf("flatMap function must return a list, got %T", res)
				}
				result = append(result, sub.Elements...)
			}

			return ListValue{
				Elements: result,
				ElemType: resultElemType,
			}, nil
		}},

		"groupBy": {block: 2, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)
			if args.Block == nil {
				return nil, fmt.Errorf("groupBy requires a block argument")
			}
			fn := *args.Block

			// These buffers stay private until all groups are complete: appending
			// here avoids repeated immutable map/list copies for large groups.
			var keys []string
			groups := make(map[string][]Value)
			for i, item := range list.Elements {
				res, err := callFunc(ctx, fn, item, IntValue{i})
				if err != nil {
					return nil, fmt.Errorf("groupBy function: %w", err)
				}
				key, ok := res.(StringValue)
				if !ok {
					return nil, fmt.Errorf("groupBy function must return String!, got %T", res)
				}
				if _, exists := groups[key.Val]; !exists {
					keys = append(keys, key.Val)
				}
				groups[key.Val] = append(groups[key.Val], item)
			}
			entries := make(map[string]Value, len(keys))
			for _, key := range keys {
				entries[key] = ListValue{Elements: groups[key], ElemType: list.ElemType}
			}
			return MapValue{Keys: keys, Entries: entries, ValType: NonNull(ListOf(list.ElemType))}, nil
		}},

		"uniq": {impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)
			result := make([]Value, 0, len(list.Elements))

			for _, item := range list.Elements {
				seen := false
				for _, existing := range result {
					if valuesEqual(existing, item) {
						seen = true
						break
					}
				}
				if !seen {
					result = append(result, item)
				}
			}

			return ListValue{
				Elements: result,
				ElemType: list.ElemType,
			}, nil
		}},

		// Stable, like sortBy: elements that compare equal keep their order.
		"sort": {params: []string{"descending"}, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)
			sorted, err := sortStable(list.Elements, list.Elements, args.GetBool("descending"))
			if err != nil {
				return nil, fmt.Errorf("sort: %w", err)
			}
			return ListValue{
				Elements: sorted,
				ElemType: list.ElemType,
			}, nil
		}},

		// The key block runs once per element, in order. Sorting is stable, so a
		// compound key can be a list (`[x.major, x.minor]`) or, mixing types, a
		// record (`{{role: x.role, name: x.name}}`). The key's bound checks it
		// at type-check time, where the block or the call learns its type.
		"sortBy": {params: []string{"descending"}, block: 1, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)

			if args.Block == nil {
				return nil, fmt.Errorf("sortBy requires a block argument")
			}
			fn := *args.Block

			keys := make([]Value, len(list.Elements))
			for i, item := range list.Elements {
				key, err := callFunc(ctx, fn, item)
				if err != nil {
					return nil, fmt.Errorf("sortBy key: %w", err)
				}
				keys[i] = key
			}

			sorted, err := sortStable(list.Elements, keys, args.GetBool("descending"))
			if err != nil {
				return nil, fmt.Errorf("sortBy: %w", err)
			}
			return ListValue{
				Elements: sorted,
				ElemType: list.ElemType,
			}, nil
		}},

		"max": {impl: listExtreme("max", true)},
		"min": {impl: listExtreme("min", false)},

		"maxBy": {block: 1, impl: listExtremeBy("maxBy", true)},
		"minBy": {block: 1, impl: listExtremeBy("minBy", false)},

		"compact": {impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)
			result := make([]Value, 0, len(list.Elements))
			for _, item := range list.Elements {
				if _, isNull := item.(NullValue); !isNull {
					result = append(result, item)
				}
			}
			elemType := list.ElemType
			if elemType != nil {
				elemType = hm.NonNull(elemType)
			}
			return ListValue{
				Elements: result,
				ElemType: elemType,
			}, nil
		}},

		// An empty list's sum is the zero of its element type, as the call has it,
		// or, for a call that doesn't say, as the list does.
		"sum": {impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)
			var total Value = IntValue{Val: 0}
			number := unwrapNonNull(args.result)
			if !isNumeric(number) {
				number = unwrapNonNull(list.ElemType)
			}
			if number == FloatType {
				total = FloatValue{Val: 0}
			}
			for _, item := range list.Elements {
				var err error
				total, err = additionEval(total, item)
				if err != nil {
					return nil, fmt.Errorf("sum: %w", err)
				}
			}
			return total, nil
		}},

		"reverse": {impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)
			reversed := slices.Clone(list.Elements)
			slices.Reverse(reversed)
			return ListValue{
				Elements: reversed,
				ElemType: list.ElemType,
			}, nil
		}},

		"reject": {block: 1, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)

			if args.Block == nil {
				return nil, fmt.Errorf("reject requires a block argument")
			}
			fn := *args.Block

			var result []Value
			for _, item := range list.Elements {
				res, err := callFunc(ctx, fn, item)
				if err != nil {
					return nil, fmt.Errorf("reject predicate: %w", err)
				}

				boolVal, ok := res.(BoolValue)
				if !ok {
					return nil, fmt.Errorf("reject predicate must return Boolean!, got %T", res)
				}

				if !boolVal.Val {
					result = append(result, item)
				}
			}

			return ListValue{
				Elements: result,
				ElemType: list.ElemType,
			}, nil
		}},

		"each": {block: 2, discardsBlock: true, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)

			if args.Block == nil {
				return nil, fmt.Errorf("each requires a block argument")
			}
			fn := *args.Block

			for i, item := range list.Elements {
				_, err := callFunc(ctx, fn, item, IntValue{i})
				if err != nil {
					return nil, fmt.Errorf("each block: %w", err)
				}
			}

			return list, nil
		}},

		"any": {block: 1, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)

			if args.Block == nil {
				return nil, fmt.Errorf("any requires a block argument")
			}
			fn := *args.Block

			for _, item := range list.Elements {
				res, err := callFunc(ctx, fn, item)
				if err != nil {
					return nil, fmt.Errorf("any predicate: %w", err)
				}

				boolVal, ok := res.(BoolValue)
				if !ok {
					return nil, fmt.Errorf("any predicate must return Boolean!, got %T", res)
				}

				if boolVal.Val {
					return BoolValue{Val: true}, nil
				}
			}

			return BoolValue{Val: false}, nil
		}},

		"all": {block: 1, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)

			if args.Block == nil {
				return nil, fmt.Errorf("all requires a block argument")
			}
			fn := *args.Block

			for _, item := range list.Elements {
				res, err := callFunc(ctx, fn, item)
				if err != nil {
					return nil, fmt.Errorf("all predicate: %w", err)
				}

				boolVal, ok := res.(BoolValue)
				if !ok {
					return nil, fmt.Errorf("all predicate must return Boolean!, got %T", res)
				}

				if !boolVal.Val {
					return BoolValue{Val: false}, nil
				}
			}

			return BoolValue{Val: true}, nil
		}},

		"map": {block: 2, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)

			if args.Block == nil {
				return nil, fmt.Errorf("map requires a block argument")
			}
			fn := *args.Block

			// Get the return type from the function's type
			if _, ok := fn.Type().(*hm.FunctionType); !ok {
				return nil, fmt.Errorf("map expects a function type, got %T", fn.Type())
			}
			resultElemType := recordedOr(fn.resultType())

			var result []Value
			for i, item := range list.Elements {
				res, err := callFunc(ctx, fn, item, IntValue{i})
				if err != nil {
					return nil, fmt.Errorf("map function: %w", err)
				}

				result = append(result, res)
			}

			return ListValue{
				Elements: result,
				ElemType: resultElemType,
			}, nil
		}},

		"filter": {block: 1, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)

			if args.Block == nil {
				return nil, fmt.Errorf("filter requires a block argument")
			}
			fn := *args.Block

			var result []Value
			for _, item := range list.Elements {
				res, err := callFunc(ctx, fn, item)
				if err != nil {
					return nil, fmt.Errorf("filter predicate: %w", err)
				}

				boolVal, ok := res.(BoolValue)
				if !ok {
					return nil, fmt.Errorf("filter predicate must return Boolean!, got %T", res)
				}

				if boolVal.Val {
					result = append(result, item)
				}
			}

			return ListValue{
				Elements: result,
				ElemType: list.ElemType,
			}, nil
		}},

		"find": {block: 1, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)

			if args.Block == nil {
				return nil, fmt.Errorf("find requires a block argument")
			}
			fn := *args.Block

			for _, item := range list.Elements {
				res, err := callFunc(ctx, fn, item)
				if err != nil {
					return nil, fmt.Errorf("find predicate: %w", err)
				}

				boolVal, ok := res.(BoolValue)
				if !ok {
					return nil, fmt.Errorf("find predicate must return Boolean!, got %T", res)
				}

				if boolVal.Val {
					return item, nil
				}
			}

			return NullValue{}, nil
		}},

		"length": {impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)
			return IntValue{Val: len(list.Elements)}, nil
		}},

		"isEmpty": {impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)
			return BoolValue{Val: len(list.Elements) == 0}, nil
		}},

		"reduce": {params: []string{"initial"}, block: 2, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)

			if args.Block == nil {
				return nil, fmt.Errorf("reduce requires a block argument")
			}
			fn := *args.Block
			accumulator, _ := args.Get("initial")

			for _, item := range list.Elements {
				result, err := callFunc(ctx, fn, accumulator, item)
				if err != nil {
					return nil, fmt.Errorf("reduce function: %w", err)
				}
				accumulator = result
			}

			return accumulator, nil
		}},

		"dropLast": {params: []string{"count"}, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)
			count := max(args.GetInt("count"), 0)
			end := max(len(list.Elements)-count, 0)
			return ListValue{
				Elements: list.Elements[:end],
				ElemType: list.ElemType,
			}, nil
		}},

		"dropFirst": {params: []string{"count"}, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)
			count := max(args.GetInt("count"), 0)
			start := min(count, len(list.Elements))
			return ListValue{
				Elements: list.Elements[start:],
				ElemType: list.ElemType,
			}, nil
		}},

		"takeFirst": {params: []string{"count"}, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)
			count := max(args.GetInt("count"), 0)
			end := min(count, len(list.Elements))
			return ListValue{
				Elements: list.Elements[:end],
				ElemType: list.ElemType,
			}, nil
		}},

		"takeLast": {params: []string{"count"}, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)
			count := max(args.GetInt("count"), 0)
			start := max(len(list.Elements)-count, 0)
			return ListValue{
				Elements: list.Elements[start:],
				ElemType: list.ElemType,
			}, nil
		}},

		"takeWhile": {block: 1, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)

			if args.Block == nil {
				return nil, fmt.Errorf("takeWhile requires a block argument")
			}
			fn := *args.Block

			var result []Value
			for _, item := range list.Elements {
				res, err := callFunc(ctx, fn, item)
				if err != nil {
					return nil, fmt.Errorf("takeWhile predicate: %w", err)
				}

				boolVal, ok := res.(BoolValue)
				if !ok {
					return nil, fmt.Errorf("takeWhile predicate must return Boolean!, got %T", res)
				}

				if !boolVal.Val {
					break
				}
				result = append(result, item)
			}

			return ListValue{
				Elements: result,
				ElemType: list.ElemType,
			}, nil
		}},

		"dropWhile": {block: 1, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)

			if args.Block == nil {
				return nil, fmt.Errorf("dropWhile requires a block argument")
			}
			fn := *args.Block

			dropping := true
			var result []Value
			for _, item := range list.Elements {
				if dropping {
					res, err := callFunc(ctx, fn, item)
					if err != nil {
						return nil, fmt.Errorf("dropWhile predicate: %w", err)
					}

					boolVal, ok := res.(BoolValue)
					if !ok {
						return nil, fmt.Errorf("dropWhile predicate must return Boolean!, got %T", res)
					}

					if boolVal.Val {
						continue
					}
					dropping = false
				}
				result = append(result, item)
			}

			return ListValue{
				Elements: result,
				ElemType: list.ElemType,
			}, nil
		}},

		"join": {params: []string{"separator"}, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			list := self.(ListValue)
			separator := args.GetString("separator")

			parts := make([]string, len(list.Elements))
			for i, item := range list.Elements {
				parts[i] = Display(item)
			}

			return ToValue(strings.Join(parts, separator))
		}},
	}
}

// listExtreme is the body of max, if greatest, or min.
func listExtreme(name string, greatest bool) func(context.Context, Value, Args) (Value, error) {
	return func(ctx context.Context, self Value, args Args) (Value, error) {
		list := self.(ListValue)
		v, err := extreme(list.Elements, list.Elements, greatest)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		return v, nil
	}
}

// listExtremeBy is the body of maxBy, if greatest, or minBy. As in sortBy, the
// key block runs once per element, in order.
func listExtremeBy(name string, greatest bool) func(context.Context, Value, Args) (Value, error) {
	return func(ctx context.Context, self Value, args Args) (Value, error) {
		list := self.(ListValue)
		if args.Block == nil {
			return nil, fmt.Errorf("%s requires a block argument", name)
		}
		fn := *args.Block
		keys := make([]Value, len(list.Elements))
		for i, item := range list.Elements {
			key, err := callFunc(ctx, fn, item)
			if err != nil {
				return nil, fmt.Errorf("%s key: %w", name, err)
			}
			keys[i] = key
		}
		v, err := extreme(list.Elements, keys, greatest)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		return v, nil
	}
}

// mapNatives are the bodies of Map's methods, which
// prelude/collections/map.dang declares.
func mapNatives() natives {
	return natives{
		"get": {params: []string{"key"}, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			m := self.(MapValue)
			key := args.GetString("key")
			if val, ok := m.Get(key); ok {
				return val, nil
			}
			return NullValue{}, nil
		}},

		"has": {params: []string{"key"}, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			m := self.(MapValue)
			_, ok := m.Get(args.GetString("key"))
			return BoolValue{Val: ok}, nil
		}},

		"with": {params: []string{"key", "value"}, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			m := self.(MapValue)
			value, _ := args.Get("value")
			result := m.With(args.GetString("key"), value)
			// The map may now hold a value of another type than it
			// recorded, so record what both fit (see joinRecordedTypes).
			result.ValType = joinRecordedTypes(m.ValType, len(m.Keys) == 0, recordedValueType(value), false)
			return result, nil
		}},

		"without": {params: []string{"key"}, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			m := self.(MapValue)
			return m.Without(args.GetString("key")), nil
		}},

		"merge": {params: []string{"other"}, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			m := self.(MapValue)
			otherVal, _ := args.Get("other")
			other, ok := otherVal.(MapValue)
			if !ok {
				return nil, fmt.Errorf("merge expects a map, got %T", otherVal)
			}
			result := m
			for _, k := range other.Keys {
				result = result.With(k, other.Entries[k])
			}
			result.ValType = joinRecordedTypes(m.ValType, len(m.Keys) == 0, other.ValType, len(other.Keys) == 0)
			return result, nil
		}},

		"keys": {impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			m := self.(MapValue)
			elems := make([]Value, len(m.Keys))
			for i, k := range m.Keys {
				elems[i] = StringValue{Val: k}
			}
			return ListValue{Elements: elems, ElemType: NonNull(StringType)}, nil
		}},

		"values": {impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			m := self.(MapValue)
			elems := make([]Value, len(m.Keys))
			for i, k := range m.Keys {
				elems[i] = m.Entries[k]
			}
			return ListValue{Elements: elems, ElemType: m.ValType}, nil
		}},

		"length": {impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			m := self.(MapValue)
			return IntValue{Val: len(m.Keys)}, nil
		}},

		"isEmpty": {impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			m := self.(MapValue)
			return BoolValue{Val: len(m.Keys) == 0}, nil
		}},

		"each": {block: 2, discardsBlock: true, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			m := self.(MapValue)
			if args.Block == nil {
				return nil, fmt.Errorf("each requires a block argument")
			}
			fn := *args.Block
			for _, k := range m.Keys {
				_, err := callFunc(ctx, fn, StringValue{Val: k}, m.Entries[k])
				if err != nil {
					return nil, fmt.Errorf("each block: %w", err)
				}
			}
			return m, nil
		}},

		"reduce": {params: []string{"initial"}, block: 3, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			m := self.(MapValue)

			if args.Block == nil {
				return nil, fmt.Errorf("reduce requires a block argument")
			}
			fn := *args.Block
			accumulator, _ := args.Get("initial")

			for _, k := range m.Keys {
				result, err := callFunc(ctx, fn, accumulator, StringValue{Val: k}, m.Entries[k])
				if err != nil {
					return nil, fmt.Errorf("reduce function: %w", err)
				}
				accumulator = result
			}

			return accumulator, nil
		}},

		"map": {block: 2, impl: func(ctx context.Context, self Value, args Args) (Value, error) {
			m := self.(MapValue)
			if args.Block == nil {
				return nil, fmt.Errorf("map requires a block argument")
			}
			fn := *args.Block
			if _, ok := fn.Type().(*hm.FunctionType); !ok {
				return nil, fmt.Errorf("map expects a function type, got %T", fn.Type())
			}
			resultValType := recordedOr(fn.resultType())

			entries := make(map[string]Value, len(m.Keys))
			for _, k := range m.Keys {
				res, err := callFunc(ctx, fn, StringValue{Val: k}, m.Entries[k])
				if err != nil {
					return nil, fmt.Errorf("map block: %w", err)
				}
				entries[k] = res
			}
			return MapValue{Keys: append([]string{}, m.Keys...), Entries: entries, ValType: resultValType}, nil
		}},
	}
}

// callFunc calls a function with the given values as arguments.
// The values are mapped to the function's parameters in order.
func callFunc(ctx context.Context, fn Value, args ...Value) (Value, error) {
	callable, ok := fn.(Callable)
	if !ok {
		return nil, fmt.Errorf("expected a function, got %T", fn)
	}

	paramNames := callable.ParameterNames()
	if len(paramNames) < len(args) {
		return nil, fmt.Errorf("function has %d parameters but %d arguments provided", len(paramNames), len(args))
	}

	callArgs := make(map[string]Value)
	for i, arg := range args {
		callArgs[paramNames[i]] = arg
	}

	return callable.Call(ctx, NewObject(NewType("_temp_", ObjectKind)), callArgs)
}
