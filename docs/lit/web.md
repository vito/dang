\use-plugin{dang}
\split-sections

# Web apps {#web}

> Meta: the part opener. The tutorial teaches by building one app; the
> reference keeps the page and anchors that error hints link
> (`danglang.org/web-apps#…`), so it stays tagged `web-apps`.

**Experimental.** The web target (`target = "web"`, `dang serve`, `dang build
--target web`) may change in any release, and says so when it runs.

A web app is a Dang module whose components keep their own state, update it
with each message their HTML sends, and ask their host for the rest: to store
something, to query or change a GraphQL API. `dang serve` runs one in the
browser or on the server; `dang build` makes one a static site.

\table-of-contents

\include-section{./web/tutorial.md}
\include-section{./web-apps.md}
