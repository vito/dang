\use-plugin{dang}
\split-sections

# The language {#language}

> Meta: the part opener doubles as the mental-model overview — the leading
> chapter (Design philosophy: principles → omissions → distinctives) plants
> the seeds so the chapters have hooks to hang things on. Note: an
> include-section call after a markdown heading nests under that heading,
> which is why the opener is an include file rather than body headings.

The everyday core: syntax, operators, functions, blocks, control flow,
errors, and effects. If you've written any modern scripting language, most of
this part is "yes, like that" — the differences are flagged where they bite.

\table-of-contents

\include-section{./language/design-philosophy.md}
\include-section{./language/syntax.md}
\include-section{./language/operators.md}
\include-section{./language/fields-functions.md}
\include-section{./language/blocks.md}
\include-section{./language/control-flow.md}
\include-section{./language/errors.md}
\include-section{./language/effects.md}
