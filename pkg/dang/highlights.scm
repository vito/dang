;; Keywords
[
  (let_token)
  (pub_token)
] @keyword
[
  (type_token)
  (interface_token)
  (union_token)
  (implements_token)
  (enum_token)
  (scalar_token)
  (fragment_token)
  (depth_token)
  (if_token)
  (else_token)
  (break_token)
  (continue_token)
  (case_token)
  (directive_token)
  (on_token)
  (import_token)
  (new_token)
  (try_token)
  (catch_token)
  (rescue_token)
  (raise_token)
  (emit_token)
  (emits_token)
  (handle_token)
  (return_token)

  (and_token)
  (or_token)
] @keyword.control

(self_keyword) @variable.special
;; `self { ... }` in a type body groups its static members.
(self_block_decl (self_token) @keyword)
;; `extend` is a keyword only in `extend type`; anywhere else it is a name.
(extend_decl (extend_token) @keyword.control)

;; Literals
;; Strings are captured piecewise, so expressions interpolated with `${...}`
;; keep their own highlighting.
(string "\"" @string)
(string (immediate_quote_token) @string)
(triple_quote_string (triple_quote) @string)
(single_quote_string "'" @string)
(single_quote_string (immediate_single_quote_token) @string)
(triple_single_quote_string (triple_single_quote) @string)
(string (string_content) @string)
(triple_quote_string (string_content) @string)
(single_quote_string (string_content) @string)
(triple_single_quote_string (string_content) @string)
(string (immediate_escape) @string.escape)
(triple_quote_string (immediate_escape) @string.escape)
(triple_quote_string
  (lang_tag_part (lang_tag_name) @label))
(triple_single_quote_string
  (lang_tag_part (lang_tag_name) @label))
;; Docstrings are verbatim: no escapes, no interpolation.
(doc_string) @string
(single_template "`" @string)
(single_template
  (single_template_part !e) @string)
(multi_template
  (multi_template_open_token) @string)
(multi_template
  (multi_template_close_token) @string)
(multi_template
  (multi_template_part !e) @string)
(multi_template
  (lang_tag_part (lang_tag_name) @label))
(int) @constant.numeric
(float) @constant.numeric
(boolean) @constant.builtin.boolean
(null) @constant.builtin

;; Comments
(comment_token) @comment.line
(upper_token) @type

;; Directives
(directive_name) @function.macro
(directive_application
  (id) @function.macro)
(directive_location
  (upper_id) @constant.builtin)

;; Operators and punctuation
[
  (equal_token)
  (plus_equal_token)
  (minus_equal_token)
  (star_equal_token)
  (slash_equal_token)
  (double_interro_token)
  (bang_token)
  (arrow_token)
  (ampersand_token)
  (equality_op)
  (relational_op)
  (additive_op)
  (multiplicative_op)
  (double_colon_token)
] @operator

(unary_expr "!" @operator)
(unary_expr "-" @operator)
(inline_fragment "!" @operator)
(union_decl "=" @operator)
;; Generic type parameters may be marked covariant (+a), contravariant (-a) or
;; invariant (=a).
(variance_mark) @operator

["{{" "}}" "{" "}" "[" "]" "(" ")"] @punctuation.bracket
;; The `(` of a call and the `[` of type arguments or an index are tokens of
;; their own, as they must touch what precedes them.
[
  (immediate_paren)
  (immediate_bracket)
] @punctuation.bracket
[
  (comma_token)
  (semi_token)
  (dot_token)
  (colon_token)
] @punctuation.delimiter
(field_selection "." @punctuation.delimiter)
["@" "|"] @punctuation.special

(spread_token) @punctuation.special

;; Whitespace before `${` is parsed as part of the interpolation token because
;; whitespace is normally an extra; keep that prefix highlighted as string.
((single_template_part
  "${" @string
  e: (_)
  "}")
  (#offset! @string 0 0 0 -2))
((multi_template_part
  "${" @string
  e: (_)
  "}")
  (#offset! @string 0 0 0 -2))

;; Template interpolation delimiters. Keep these after the generic bracket
;; captures so the closing `}` is highlighted as interpolation punctuation.
((single_template_part
  "${" @punctuation.special
  e: (_)
  "}")
  (#trim! @punctuation.special 0 1 0 0))
((single_template_part
  "${"
  e: (_)
  "}" @punctuation.special)
  (#trim! @punctuation.special 0 1 0 0))
((multi_template_part
  "${" @punctuation.special
  e: (_)
  "}")
  (#trim! @punctuation.special 0 1 0 0))
((multi_template_part
  "${"
  e: (_)
  "}" @punctuation.special)
  (#trim! @punctuation.special 0 1 0 0))
(interpolation "${" @punctuation.special)
(interpolation "}" @punctuation.special)

;; Identifiers - using more generic patterns
(symbol) @variable
(auto_call_symbol (id) @variable)
(call (symbol) @function.method)
(symbol_block (symbol) @function.method)

;; Key-value pairs
(key_value
  (word_token) @property)
(key_value
  (raw_word_token) @property)

;; Special highlighting for built-in functions
((call
  (symbol) @function.builtin)
  (#match? @function.builtin "^(assert|print|loop|toJSON|toString)$"))
((symbol_block
  (symbol) @function.builtin)
  (#match? @function.builtin "^(assert|print|loop|toJSON|toString)$"))

;; Field selections
(select_or_call
  (field_id) @function.method)

;; Object selection (multi-field selection)
(object_selection) @punctuation.bracket
(field_selection
  (id) @property)
(object_type_field
  key: (id) @property)
;; A reserved word written as a field or key name (`{{ rescue }}`) is a name,
;; not a keyword.
(field_selection
  (reserved_name (_) @property))
(key_value
  (reserved_name (_) @property))
(object_type_field
  (reserved_name (_) @property))

;; Error highlighting
(ERROR) @error

;; Field definitions
(type_and_block_field
  (symbol) @function.method)
(type_and_args_field
  (symbol) @function.method)
(type_and_args_and_block_field
  (symbol) @function.method)
(type_and_value_field
  (symbol) @function.method)
(value_only_field
  (symbol) @function.method)
(type_only_field
  (symbol) @function.method)
(type_only_fun_field
  (symbol) @function.method)

(arg_with_block_default
  (symbol) @variable.parameter)
(arg_with_type
  (symbol) @variable.parameter)
(arg_with_default
  (symbol) @variable.parameter)
(block_param
  (symbol) @variable.parameter)

;; Object definitions
(object_decl (symbol) @type)
;; The type an `extend type` adds to; every part of a dotted name.
(extended_name (symbol) @type)
(implements (symbol) @type)
(interface_decl (symbol) @type)
(union_decl (symbol) @type)
(enum_decl (symbol) @type)
(enum_decl (caps_symbol) @property)
(scalar_decl (symbol) @type)
;; The type of an inline fragment: `... on Type {{ ... }}`.
(inline_fragment type_name: (symbol) @type)

;; Named fragments: `fragment Name on Type {{ ... }}`, spread as `...Name`.
;; Fragment names are type-level names, so they highlight like the types they
;; select from.
(fragment_decl name: (symbol) @type)
(fragment_decl type_name: (symbol) @type)
(fragment_spread name: (symbol) @type)

;; Generics: a type parameter (`[a, +b: Ordered]`) and a type variable in a
;; type (`[a]!`) are types.
(type_param name: (word_token) @type)
(type_variable) @type
