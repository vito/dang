package dang

import (
	"context"
	"fmt"
	"slices"

	"github.com/vito/dang/v2/pkg/hm"
)

// queryRecord is a record of a query block's body, or a mutation block's, one
// of whose fields is being inferred. Its fields are the response's, so nothing
// in the block can read one: an argument is evaluated, in the scope around the
// block, before there is a response.
type queryRecord struct {
	record   *ObjectLiteral
	frame    *Type
	field    string
	mutation bool
	outer    *queryRecord
}

type (
	queryBodyKey   struct{}
	queryRecordKey struct{}
)

// queryBodyPart is what a query block's body, or a field of a record of it,
// holds: if a record literal, one of the body (see queryRecord), where one
// inside an argument is a value as any other.
type queryBodyPart struct {
	node     Node
	mutation bool
}

func withQueryBody(ctx context.Context, body Node, mutation bool) context.Context {
	return context.WithValue(ctx, queryBodyKey{}, queryBodyPart{node: queryBody(body), mutation: mutation})
}

// withinQueryRecord marks ctx for inferring field of o, a record literal whose
// fields are bound in frame, when o is a record of a query block's body.
func withinQueryRecord(ctx context.Context, o *ObjectLiteral, frame *Type, field *FieldDecl) context.Context {
	part, _ := ctx.Value(queryBodyKey{}).(queryBodyPart)
	if part.node != Node(o) {
		return ctx
	}
	outer, _ := ctx.Value(queryRecordKey{}).(*queryRecord)
	ctx = context.WithValue(ctx, queryRecordKey{}, &queryRecord{record: o, frame: frame, field: field.Name.Name, mutation: part.mutation, outer: outer})
	return withQueryBody(ctx, field.Value, part.mutation)
}

// checkQueryRecordName refuses name, looked up in env, where it names a field
// of a record of the query block being inferred. As in any record, a field's
// own name is the one outside the record.
func checkQueryRecordName(ctx context.Context, env hm.Env, name string) error {
	records, _ := ctx.Value(queryRecordKey{}).(*queryRecord)
	if records == nil {
		return nil
	}
	reads, _ := ctx.Value(localReadsKey{}).(*localReads)
	r, _ := records.lookup(env, name, reads)
	if r == nil {
		return nil
	}
	block, first := "query", "fetch it in a query"
	if r.mutation {
		block, first = "mutation", "send it in a mutation"
	}
	return fmt.Errorf("`%s` is a field of this %s block's record, whose data isn't there until the %s is answered: to mean the `%s` outside the block, rename the field; to use the field's data, %s of its own first",
		name, block, block, name, first)
}

// lookup finds the record, r or one around it, that name reaches a field of,
// looked up in env, or none if something else binds it (found). It is a field
// whichever is written first, though the record's frame binds only those
// inferred so far.
func (r *queryRecord) lookup(env hm.Env, name string, reads *localReads) (rec *queryRecord, found bool) {
	switch e := env.(type) {
	case *OverlayTypeScope:
		if rec, found := r.lookup(e.primary, name, reads); found {
			return rec, true
		}
		return r.lookup(e.lexical, name, reads)
	case *Type:
		for rec := r; rec != nil; rec = rec.outer {
			if rec.frame == e {
				if name != rec.field && slices.ContainsFunc(rec.record.Fields, func(f *FieldDecl) bool { return f.Name.Name == name }) {
					return rec, true
				}
				break
			}
		}
		// A null check's refinement of a name isn't what binds it (see
		// localReads.resolve).
		if _, bound := e.vars[name]; bound && (!e.narrowed[name] || reads.declares(e, name)) {
			return nil, true
		}
		if e.Parent != nil {
			return r.lookup(e.Parent, name, reads)
		}
	}
	return nil, false
}
