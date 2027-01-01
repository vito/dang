// playground.js — progressive enhancement for \dang-playground blocks.
//
// Each block is authored as:
//
//   <div class="dang-playground" data-dang-playground>
//     <pre class="dang-playground-fallback">…source…</pre>
//   </div>
//
// Without JS the reader still sees the source. With JS we turn it into an
// editable, runnable widget backed by the Dang WebAssembly module
// (js/dang.wasm.gz, built from cmd/dang-playground). The wasm is fetched lazily
// on the first Run so the page stays light.
//
// A block additionally marked data-dang-github gains a "Sign in with GitHub"
// control. After the OAuth web flow (see docs/functions/github/*), the access
// token is handed back in the URL fragment, stashed in sessionStorage, and
// passed to dangEval so an `import GitHub` in the snippet resolves against the
// live GitHub schema — introspection and queries run straight from the browser.

(function () {
  "use strict";

  // Resolve sibling assets relative to this script's own URL, so paths work
  // regardless of the page's location or base URL.
  var SELF = (document.currentScript && document.currentScript.src) || "";
  function asset(name) {
    try {
      return new URL(name, SELF || document.baseURI).href;
    } catch (e) {
      return "js/" + name;
    }
  }

  // ── GitHub auth (for data-dang-github playgrounds) ────────────────────────
  //
  // The token only ever lives in sessionStorage — cleared when the tab closes,
  // never sent anywhere but GitHub's own API. The OAuth code↔token exchange
  // (which needs the client secret) happens in the /github/* Cloudflare
  // Functions; everything here is just plumbing the resulting token around.

  var GH_TOKEN_KEY = "dang.gh_token";

  function ghToken() {
    try {
      return sessionStorage.getItem(GH_TOKEN_KEY) || "";
    } catch (e) {
      return "";
    }
  }

  function ghSetToken(t) {
    try {
      if (t) sessionStorage.setItem(GH_TOKEN_KEY, t);
      else sessionStorage.removeItem(GH_TOKEN_KEY);
    } catch (e) { /* sessionStorage unavailable; sign-in just won't persist */ }
  }

  // Kick off the OAuth web flow, returning to this page afterwards.
  function ghSignIn() {
    window.location.href =
      "/github/login?return=" + encodeURIComponent(window.location.pathname);
  }

  // On load, capture a token handed back in the URL fragment (#gh_token=…),
  // persist it, then strip the fragment so it doesn't linger in the URL/history.
  function ghCaptureToken() {
    var hash = window.location.hash || "";
    if (hash.indexOf("gh_token=") === -1) return;
    var params = new URLSearchParams(hash.replace(/^#/, ""));
    var t = params.get("gh_token");
    if (t) ghSetToken(t);
    var clean = window.location.pathname + window.location.search;
    try {
      window.history.replaceState(null, "", clean);
    } catch (e) {
      window.location.hash = "";
    }
  }

  // ── lazy WASM loader (shared across all playgrounds) ──────────────────────

  let dangPromise = null;
  let execPromise = null;

  // Inject Go's wasm_exec.js (defines the Go global) on demand, so pages
  // without a playground never load it.
  function loadWasmExec() {
    if (execPromise) return execPromise;
    execPromise = new Promise(function (resolve, reject) {
      if (typeof Go === "function") {
        resolve();
        return;
      }
      var s = document.createElement("script");
      s.src = asset("wasm_exec.js");
      s.onload = function () { resolve(); };
      s.onerror = function () {
        execPromise = null; // the next use tries again
        reject(new Error("failed to load wasm_exec.js"));
      };
      document.head.appendChild(s);
    });
    return execPromise;
  }

  // The module ships gzipped (docs/build.sh): raw, it's over Cloudflare Pages'
  // 25 MiB per-file limit. Decompress it here, unless the server already did —
  // a host that serves .gz with Content-Encoding: gzip hands fetch the decoded
  // bytes — telling the two apart by the gzip magic number.
  function gunzip(buf) {
    var head = new Uint8Array(buf, 0, Math.min(2, buf.byteLength));
    if (head[0] !== 0x1f || head[1] !== 0x8b) return buf;
    if (typeof DecompressionStream !== "function") {
      throw new Error("this browser can't decompress dang.wasm.gz (no DecompressionStream)");
    }
    var stream = new Blob([buf]).stream().pipeThrough(new DecompressionStream("gzip"));
    return new Response(stream).arrayBuffer();
  }

  function loadDang() {
    if (dangPromise) return dangPromise;
    dangPromise = loadWasmExec().then(function () {
      return new Promise(function (resolve, reject) {
      var go = new Go();
      // main() calls window.onDangReady once the exports are registered.
      window.onDangReady = function () {
        resolve({
          eval: window.dangEval,
          replEval: window.dangReplEval,
          literateEval: window.dangLiterateEval,
          literateFailEval: window.dangLiterateFailEval,
          replReset: window.dangReplReset,
          appLoad: window.dangAppLoad,
          appPost: window.dangAppPost,
          appReset: window.dangAppReset,
          appAssets: window.dangAppAssets,
        });
      };
      fetch(asset("dang.wasm.gz"))
        .then(function (resp) {
          if (!resp.ok) throw new Error("failed to fetch dang.wasm.gz (" + resp.status + ")");
          return resp.arrayBuffer();
        })
        .then(gunzip)
        .then(function (bytes) {
          return WebAssembly.instantiate(bytes, go.importObject);
        })
        .then(function (result) {
          go.run(result.instance); // runs until the module blocks; do not await
        })
        .catch(reject);
      });
    });
    dangPromise.catch(function () { dangPromise = null; }); // the next use tries again
    return dangPromise;
  }

  // ── syntax highlighting (tree-sitter) ─────────────────────────────────────
  //
  // Reuses the in-repo grammar (tree-sitter-dang.wasm) and highlight query
  // (dang-highlights.scm) — the same ones the editors use — via web-tree-sitter.
  // Small (~140KB gzipped) and loaded eagerly, separate from the heavy eval
  // module, so editing feels instant.

  var tsPromise = null;
  var ts = null; // { parser, query, injQuery, mod } once ready

  function loadTreeSitter() {
    if (tsPromise) return tsPromise;
    tsPromise = (async function () {
      var mod = await import(asset("tree-sitter.js"));
      await mod.Parser.init({ locateFile: function (name) { return asset(name); } });
      var lang = await mod.Language.load(asset("tree-sitter-dang.wasm"));
      var parser = new mod.Parser();
      parser.setLanguage(lang);
      var scm = await fetch(asset("dang-highlights.scm")).then(function (r) { return r.text(); });
      var query = new mod.Query(lang, scm);
      // Injection query: highlights language-tagged templates (```toml … ```)
      // with the tagged language. Best-effort — absent, blocks stay plain Dang.
      var injQuery = null;
      try {
        var injScm = await fetch(asset("dang-injections.scm")).then(function (r) { return r.text(); });
        injQuery = new mod.Query(lang, injScm);
      } catch (e) {
        if (window.console) console.warn("dang playground: injection query unavailable:", e);
      }
      ts = { parser: parser, query: query, injQuery: injQuery, mod: mod };
      return ts;
    })().catch(function (err) {
      // Highlighting is best-effort; fall back to plain text on failure.
      if (window.console) console.warn("dang playground: highlighting unavailable:", err);
      return null;
    });
    return tsPromise;
  }

  // ── embedded-language grammars (for injected ```lang … ``` blocks) ─────────
  //
  // Each is its own tree-sitter grammar + highlight query, loaded lazily the
  // first time a block on the page uses that tag (bash/ruby are big, ~1–2MB, so
  // pages without them never pay). sh/rb/yml alias onto their grammar; go parses
  // inside a synthetic package so bare fragments colour (mirrors highlight.go's
  // wrapPrefix). Keep this table in lockstep with docs/go/highlight.go.

  var EMBEDDED = {
    toml:  { wasm: "tree-sitter-toml.wasm",  scm: "toml-highlights.scm" },
    yaml:  { wasm: "tree-sitter-yaml.wasm",  scm: "yaml-highlights.scm" },
    yml:   { wasm: "tree-sitter-yaml.wasm",  scm: "yaml-highlights.scm" },
    ruby:  { wasm: "tree-sitter-ruby.wasm",  scm: "ruby-highlights.scm" },
    rb:    { wasm: "tree-sitter-ruby.wasm",  scm: "ruby-highlights.scm" },
    bash:  { wasm: "tree-sitter-bash.wasm",  scm: "bash-highlights.scm" },
    sh:    { wasm: "tree-sitter-bash.wasm",  scm: "bash-highlights.scm" },
    shell: { wasm: "tree-sitter-bash.wasm",  scm: "bash-highlights.scm" },
    go:    { wasm: "tree-sitter-go.wasm",    scm: "go-highlights.scm", wrap: "package p\n" },
  };

  var embedded = {}; // tag -> { ready, parser, query, wrap } | { loading: true }

  // Block highlight-refresh callbacks, re-run when a lazily-loaded embedded
  // grammar arrives so injected blocks repaint once their grammar is ready.
  var rehighlighters = [];
  function refreshHighlights() {
    for (var i = 0; i < rehighlighters.length; i++) rehighlighters[i]();
  }

  // Return the loaded grammar for tag synchronously, or null — kicking off the
  // (one-time) load and a repaint-on-arrival when it isn't ready yet.
  function embeddedLang(tag) {
    var key = tag.toLowerCase();
    var cfg = EMBEDDED[key];
    if (!cfg || !ts) return null;
    var slot = embedded[key];
    if (slot) return slot.ready ? slot : null; // ready, loading, or failed
    embedded[key] = { loading: true };
    (async function () {
      var lang = await ts.mod.Language.load(asset(cfg.wasm));
      var parser = new ts.mod.Parser();
      parser.setLanguage(lang);
      var scm = await fetch(asset(cfg.scm)).then(function (r) { return r.text(); });
      var query = new ts.mod.Query(lang, scm);
      embedded[key] = { ready: true, parser: parser, query: query, wrap: cfg.wrap || "" };
    })().then(refreshHighlights, function (err) {
      if (window.console) console.warn("dang playground: " + tag + " highlighting unavailable:", err);
      embedded[key] = { ready: true, parser: null }; // don't retry
    });
    return null;
  }

  function escapeHtml(s) {
    return s.replace(/[&<>]/g, function (c) {
      return c === "&" ? "&amp;" : c === "<" ? "&lt;" : "&gt;";
    });
  }

  // Map a tree-sitter capture name (e.g. "constant.numeric") to a token
  // class, themed by syntax.css. This mirrors captureClass in
  // docs/go/highlight.go (the two must stay in lockstep), so the editors
  // match the statically-highlighted blocks span for span.
  function tokenClass(name) {
    switch (name) {
      case "variable.special": return "tok-self";
      case "function.builtin": return "tok-builtin";
      case "function.macro": return "tok-directive";
      case "string.escape": return "tok-escape";
      case "property": return "tok-property";
      case "label": return "tok-label";
      case "type": return "tok-type";
    }
    switch (name.split(".")[0]) {
      case "keyword": return "tok-keyword";
      case "constant": case "number": return "tok-number";
      case "string": return "tok-string";
      case "comment": return "tok-comment";
      case "operator": return "tok-operator";
      case "punctuation": return "tok-punct";
      case "function": return "tok-function";
      case "variable": return "tok-variable";
    }
    return null;
  }

  // classify(langObj, src) -> a token class per character (null where unstyled),
  // using langObj's parser + highlight query. langObj.wrap, when set, is a
  // synthetic prefix that makes a bare fragment parse (e.g. Go's "package p\n");
  // its captures are shifted back so they line up with src.
  function classify(langObj, src) {
    var names = new Array(src.length).fill(null);
    if (!langObj || !langObj.parser) return names;
    var wrap = langObj.wrap || "";
    var tree = langObj.parser.parse(wrap + src);
    var caps = langObj.query.captures(tree.rootNode);
    // Wider captures first, narrower (and later) override.
    caps.sort(function (a, b) {
      var d = a.node.startIndex - b.node.startIndex;
      if (d) return d;
      return (b.node.endIndex - b.node.startIndex) - (a.node.endIndex - a.node.startIndex);
    });
    for (var i = 0; i < caps.length; i++) {
      var c = caps[i], cls = tokenClass(c.name);
      if (!cls) continue; // unmapped captures (e.g. @error) stay unstyled
      var s = c.node.startIndex - wrap.length, e = c.node.endIndex - wrap.length;
      if (e <= 0 || s >= src.length) continue;
      if (s < 0) s = 0;
      if (e > src.length) e = src.length;
      for (var j = s; j < e; j++) names[j] = cls;
    }
    tree.delete();
    return names;
  }

  // Overwrite, in place, the class of every byte inside a language-tagged
  // template (```toml … ```) with that language's own highlighting. Mirrors
  // applyInjections in docs/go/highlight.go: run the injection query, merge the
  // per-token @injection.content captures into contiguous segments (so ${…}
  // interpolation stays Dang), and re-classify each with the tagged grammar.
  function applyInjections(src, names) {
    if (!ts.injQuery) return;
    var tree = ts.parser.parse(src);
    var matches = ts.injQuery.matches(tree.rootNode);
    for (var m = 0; m < matches.length; m++) {
      var caps = matches[m].captures, lang = "", ranges = [];
      for (var i = 0; i < caps.length; i++) {
        if (caps[i].name === "injection.language") lang = caps[i].node.text;
        else if (caps[i].name === "injection.content")
          ranges.push([caps[i].node.startIndex, caps[i].node.endIndex]);
      }
      var langObj = lang ? embeddedLang(lang) : null;
      if (!langObj) continue; // no grammar for the tag, or not loaded yet
      ranges.sort(function (a, b) { return a[0] - b[0]; });
      var segs = [];
      for (var r = 0; r < ranges.length; r++) {
        var last = segs[segs.length - 1];
        if (last && last[1] === ranges[r][0]) last[1] = ranges[r][1];
        else segs.push([ranges[r][0], ranges[r][1]]);
      }
      for (var s = 0; s < segs.length; s++) {
        var sub = classify(langObj, src.slice(segs[s][0], segs[s][1]));
        for (var j = 0; j < sub.length; j++) names[segs[s][0] + j] = sub[j];
      }
    }
    tree.delete();
  }

  // Build highlighted HTML for a Dang source, re-highlighting any embedded
  // language-tagged templates with their own grammar.
  function highlightHtml(src) {
    if (!ts) return escapeHtml(src);
    var names = classify(ts, src);
    applyInjections(src, names);
    // Coalesce runs of equal class into spans.
    var out = "", k = 0;
    while (k < src.length) {
      var cls = names[k], start = k;
      while (k < src.length && names[k] === cls) k++;
      var chunk = escapeHtml(src.slice(start, k));
      out += cls ? '<span class="' + cls + '">' + chunk + "</span>" : chunk;
    }
    return out;
  }

  // ── editor autosizing ─────────────────────────────────────────────────────
  //
  // Every editor textarea autosizes to its content by measuring scrollHeight.
  // The measurement is only valid for the width (and font) it was taken at:
  // wrapping changes when the viewport narrows and again when the monospace
  // webfont arrives. Each widget registers its autosize here so one shared,
  // frame-throttled pass can re-measure them all on those events.

  var autosizers = [];
  var autosizeQueued = false;
  function autosizeAll() {
    if (autosizeQueued) return;
    autosizeQueued = true;
    requestAnimationFrame(function () {
      autosizeQueued = false;
      for (var i = 0; i < autosizers.length; i++) autosizers[i]();
    });
  }
  window.addEventListener("resize", autosizeAll);
  if (document.fonts && document.fonts.ready) document.fonts.ready.then(autosizeAll);

  // fitEditor makes an editor's textarea as tall as its code, with no cap,
  // as every editor is (the highlight layer under it fills its box, so the
  // two stay aligned at any height). Measuring takes its height off for a
  // moment, which would shrink the page and, near its end, scroll it: the
  // editor's box keeps its height while the textarea is measured.
  function fitEditor(textarea) {
    var box = textarea.parentNode;
    box.style.minHeight = box.offsetHeight + "px";
    textarea.style.height = "auto";
    textarea.style.height = textarea.scrollHeight + "px";
    box.style.minHeight = "";
  }

  // ── output rendering ──────────────────────────────────────────────────────

  var STAGE_LABEL = { parse: "Parse error", type: "Type error", eval: "Runtime error", auth: "GitHub error" };

  function renderOutput(out, res) {
    out.innerHTML = "";
    out.classList.remove("is-error", "is-empty");

    if (res.output) {
      var pre = document.createElement("div");
      pre.className = "dang-playground-stdout";
      pre.textContent = res.output;
      out.appendChild(pre);
    }

    var line = document.createElement("div");
    if (res.ok) {
      line.className = "dang-playground-result";
      // Highlight the result like the input (highlightHtml escapes it).
      line.innerHTML = "=&gt; " + highlightHtml(res.value);
    } else {
      out.classList.add("is-error");
      line.className = "dang-playground-error";
      var label = STAGE_LABEL[res.stage] || "Error";
      line.textContent = label + ": " + res.error;
    }
    out.appendChild(line);
  }

  // ── widget construction ───────────────────────────────────────────────────

  function enhance(container) {
    var fallback = container.querySelector(".dang-playground-fallback");
    if (!fallback) return;
    // Read the source without any controls another script may have injected
    // (e.g. the feedback link), so they don't leak into the editable code.
    var seed = fallback.cloneNode(true);
    seed.querySelectorAll(".dang-fb").forEach(function (n) { n.remove(); });
    var source = seed.textContent.replace(/\s+$/, "");
    // The fallback is highlighted at build time with the same tok-* spans
    // tree-sitter produces, so it can seed the editor's highlight layer and
    // the code stays colored from first paint until the grammar loads.
    var seedCode = seed.querySelector("code");
    var seedHtml = seedCode ? seedCode.innerHTML : null;
    var isGitHub = container.hasAttribute("data-dang-github");
    container.innerHTML = "";

    // Inline controls in the block's corner, matching the literate blocks
    // (hover-revealed; always shown on touch) — no persistent toolbar or label.
    var controls = document.createElement("div");
    controls.className = "dang-literate-controls";
    // GitHub auth control (only on data-dang-github blocks). updateAuth()
    // reflects the current sign-in state; it's re-run after sign-in/out.
    var authBtn = null;
    function updateAuth() {
      if (!authBtn) return;
      if (ghToken()) {
        authBtn.textContent = "Sign out of GitHub";
        authBtn.title = "Signed in. Click to forget the token.";
      } else {
        authBtn.textContent = "Sign in with GitHub";
        authBtn.title = "Authorize so `import GitHub` can reach the API.";
      }
    }
    if (isGitHub) {
      authBtn = document.createElement("button");
      authBtn.className = "dang-playground-btn dang-playground-github";
      authBtn.type = "button";
      authBtn.addEventListener("click", function () {
        if (ghToken()) {
          ghSetToken("");
          updateAuth();
        } else {
          ghSignIn();
        }
      });
      updateAuth();
    }
    var resetBtn = document.createElement("button");
    resetBtn.className = "dang-playground-btn dang-playground-reset";
    resetBtn.type = "button";
    resetBtn.textContent = "Reset";
    var runBtn = document.createElement("button");
    runBtn.className = "dang-playground-btn dang-playground-run";
    runBtn.type = "button";
    runBtn.textContent = "Run ▶";
    if (authBtn) controls.appendChild(authBtn);
    controls.appendChild(resetBtn);
    controls.appendChild(runBtn);

    // Editor: a transparent textarea layered over a highlighted <pre>. Both
    // share identical metrics so the caret lines up with the colored text.
    var editorWrap = document.createElement("div");
    editorWrap.className = "dang-playground-editor";

    var highlight = document.createElement("pre");
    highlight.className = "dang-playground-highlight";
    highlight.setAttribute("aria-hidden", "true");

    var editor = document.createElement("textarea");
    editor.className = "dang-playground-input";
    editor.spellcheck = false;
    editor.setAttribute("autocomplete", "off");
    editor.setAttribute("autocapitalize", "off");
    editor.setAttribute("autocorrect", "off");
    // rows=1, like the REPL input: the default two-row minimum would keep a
    // single-line snippet two lines tall even after autosize.
    editor.setAttribute("rows", "1");
    editor.value = source;

    editorWrap.appendChild(highlight);
    editorWrap.appendChild(editor);

    // Output.
    var output = document.createElement("div");
    output.className = "dang-playground-output is-empty";
    output.textContent = "";

    container.appendChild(editorWrap);
    container.appendChild(output);
    container.appendChild(controls);

    function rehighlight() {
      highlight.innerHTML = highlightHtml(editor.value);
    }
    function autosize() { fitEditor(editor); }
    autosizers.push(autosize);
    if (seedHtml && !ts) {
      highlight.innerHTML = seedHtml;
    } else {
      rehighlight();
    }
    autosize();
    editor.addEventListener("input", function () {
      rehighlight();
      autosize();
    });
    // Re-render as soon as the (small) grammar finishes loading, taking over
    // from the build-time seed.
    rehighlighters.push(rehighlight);
    loadTreeSitter().then(function () { rehighlight(); });

    // Tab inserts two spaces instead of moving focus.
    editor.addEventListener("keydown", function (e) {
      if (e.key === "Tab") {
        e.preventDefault();
        var s = editor.selectionStart, en = editor.selectionEnd;
        editor.value = editor.value.slice(0, s) + "  " + editor.value.slice(en);
        editor.selectionStart = editor.selectionEnd = s + 2;
        rehighlight();
        autosize();
      }
      // Cmd/Ctrl+Enter runs.
      if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) {
        e.preventDefault();
        run();
      }
    });

    resetBtn.addEventListener("click", function () {
      editor.value = source;
      rehighlight();
      autosize();
      output.className = "dang-playground-output is-empty";
      output.innerHTML = "";
    });

    var running = false;
    function run() {
      if (running) return;
      var token = isGitHub ? ghToken() : "";
      if (isGitHub && !token) {
        // Don't bother compiling: `import GitHub` can't resolve without a token.
        output.className = "dang-playground-output is-error";
        output.innerHTML = "";
        var hint = document.createElement("div");
        hint.className = "dang-playground-error";
        hint.textContent = "Sign in with GitHub first — `import GitHub` needs an authorized token.";
        output.appendChild(hint);
        return;
      }
      running = true;
      runBtn.disabled = true;
      runBtn.textContent = "Running…";
      output.className = "dang-playground-output";
      output.textContent = isGitHub ? "Querying GitHub…" : "Compiling…";
      loadDang()
        .then(function (dang) {
          // dang.eval returns a Promise (it may hit the network for GitHub).
          return dang.eval(editor.value, token);
        })
        .then(function (res) {
          output.textContent = "";
          renderOutput(output, res);
        })
        .catch(function (err) {
          output.className = "dang-playground-output is-error";
          output.textContent = "Failed to load playground: " + (err && err.message ? err.message : err);
        })
        .then(function () {
          running = false;
          runBtn.disabled = false;
          runBtn.textContent = "Run ▶";
        });
    }
    runBtn.addEventListener("click", run);
  }

  // ── REPL ──────────────────────────────────────────────────────────────────
  //
  // A read-eval-print loop layered on the same wasm + highlighting stack as the
  // playground. Each accepted entry is appended to a transcript and evaluated
  // against a persistent, long-running session held in the wasm module (see
  // dangReplEval in cmd/dang-playground) — definitions accumulate without
  // re-running earlier entries. The prompt and "=>" result match the CLI REPL
  // so the two feel like the same tool.

  // Each REPL component gets a distinct session id so multiple REPLs on one
  // page keep independent state. The wasm side creates the session lazily.
  var nextReplSession = 0;

  // Heuristic: is the bracket nesting of src balanced? Used to decide whether a
  // bare Enter should evaluate (balanced) or insert a continuation newline. We
  // skip over string and comment contents so their brackets don't count. It's
  // best-effort — Shift+Enter always inserts a newline and Ctrl/Cmd+Enter (and
  // the Run button) always evaluate, so a wrong guess is never a dead end.
  function bracketsBalanced(src) {
    var depth = 0, i = 0, n = src.length;
    while (i < n) {
      var c = src[i];
      if (c === "#") { // line comment
        while (i < n && src[i] !== "\n") i++;
        continue;
      }
      if (c === '"' || c === "`") { // string literal (opaque, incl. interpolation)
        var q = c;
        i++;
        while (i < n && src[i] !== q) { if (src[i] === "\\") i++; i++; }
        i++;
        continue;
      }
      if (c === "(" || c === "[" || c === "{") depth++;
      else if (c === ")" || c === "]" || c === "}") depth--;
      i++;
    }
    return depth <= 0;
  }

  // Render one REPL entry's result into its output element. Like renderOutput,
  // but a successful entry with no value and no output shows nothing (so plain
  // declarations don't leave a bare "=>").
  function renderReplOutput(out, res) {
    out.innerHTML = "";
    out.classList.remove("is-error", "is-empty");
    if (res.output) {
      var pre = document.createElement("div");
      pre.className = "dang-playground-stdout";
      pre.textContent = res.output;
      out.appendChild(pre);
    }
    if (res.ok) {
      if (res.value !== "") {
        var line = document.createElement("div");
        line.className = "dang-playground-result";
        // Highlight the result like the input (highlightHtml escapes it).
        line.innerHTML = "=&gt; " + highlightHtml(res.value);
        out.appendChild(line);
      }
    } else {
      out.classList.add("is-error");
      var err = document.createElement("div");
      err.className = "dang-playground-error";
      var label = STAGE_LABEL[res.stage] || "Error";
      err.textContent = label + ": " + res.error;
      out.appendChild(err);
    }
    if (!out.firstChild) out.classList.add("is-empty");
  }

  function enhanceRepl(container) {
    var fallback = container.querySelector(".dang-repl-fallback");
    if (!fallback) return;
    var seed = fallback.cloneNode(true);
    seed.querySelectorAll(".dang-fb").forEach(function (n) { n.remove(); });
    var seedSource = seed.textContent.replace(/\s+$/, "");
    // Build-time tok-* spans, used to seed the input row's highlight layer
    // (see enhance()).
    var seedCode = seed.querySelector("code");
    var seedHtml = seedCode ? seedCode.innerHTML : null;
    container.innerHTML = "";

    // Toolbar.
    var bar = document.createElement("div");
    bar.className = "dang-repl-bar";
    var label = document.createElement("span");
    label.className = "dang-repl-label";
    label.textContent = "Dang REPL · Enter to run · Shift+Enter for newline";
    var spacer = document.createElement("span");
    spacer.style.flex = "1";
    var resetBtn = document.createElement("button");
    resetBtn.className = "dang-playground-btn dang-repl-reset";
    resetBtn.type = "button";
    resetBtn.textContent = "Reset";
    var runBtn = document.createElement("button");
    runBtn.className = "dang-playground-btn dang-playground-run dang-repl-run";
    runBtn.type = "button";
    runBtn.textContent = "Run ▶";
    bar.appendChild(label);
    bar.appendChild(spacer);
    bar.appendChild(resetBtn);
    bar.appendChild(runBtn);

    // Body: a scrolling transcript followed by the live input row.
    var body = document.createElement("div");
    body.className = "dang-repl-body";

    var transcript = document.createElement("div");
    transcript.className = "dang-repl-transcript";

    var inputRow = document.createElement("div");
    inputRow.className = "dang-repl-inputrow";
    var prompt = document.createElement("span");
    prompt.className = "dang-repl-prompt";
    prompt.textContent = "dang>";
    var editorWrap = document.createElement("div");
    editorWrap.className = "dang-repl-editor";
    var highlight = document.createElement("pre");
    highlight.className = "dang-repl-highlight";
    highlight.setAttribute("aria-hidden", "true");
    var input = document.createElement("textarea");
    input.className = "dang-repl-input";
    input.spellcheck = false;
    input.setAttribute("autocomplete", "off");
    input.setAttribute("autocapitalize", "off");
    input.setAttribute("autocorrect", "off");
    input.setAttribute("rows", "1");
    input.value = seedSource;
    editorWrap.appendChild(highlight);
    editorWrap.appendChild(input);
    inputRow.appendChild(prompt);
    inputRow.appendChild(editorWrap);

    body.appendChild(transcript);
    body.appendChild(inputRow);
    container.appendChild(bar);
    container.appendChild(body);

    // Handle for this REPL's persistent wasm-side session.
    var sessionId = nextReplSession++;

    function rehighlight() {
      highlight.innerHTML = highlightHtml(input.value);
    }
    // Re-highlight the live input plus any transcript entries rendered before
    // tree-sitter finished loading. The lazy stdlib REPLs evaluate their seed
    // synchronously on Run — before loadTreeSitter() resolves — so that first
    // entry comes out as plain text and must be repainted once highlighting is
    // ready. (Each codehl's textContent is exactly its source.)
    function rehighlightAll() {
      rehighlight();
      var hls = transcript.querySelectorAll(".dang-repl-codehl");
      for (var i = 0; i < hls.length; i++) {
        hls[i].innerHTML = highlightHtml(hls[i].textContent);
      }
    }
    function autosize() { fitEditor(input); }
    autosizers.push(autosize);
    if (seedHtml && !ts) {
      highlight.innerHTML = seedHtml;
    } else {
      rehighlight();
    }
    autosize();
    input.addEventListener("input", function () {
      rehighlight();
      autosize();
    });
    rehighlighters.push(rehighlightAll);
    loadTreeSitter().then(rehighlightAll);

    // Append a finished entry (highlighted source + its result) to the
    // transcript. Returns the result element so callers can fill it in.
    function appendEntry(src, res) {
      var entry = document.createElement("div");
      entry.className = "dang-repl-entry";

      var code = document.createElement("div");
      code.className = "dang-repl-code";
      var p = document.createElement("span");
      p.className = "dang-repl-prompt";
      p.textContent = "dang>";
      var hl = document.createElement("pre");
      hl.className = "dang-repl-codehl";
      hl.innerHTML = highlightHtml(src);
      code.appendChild(p);
      code.appendChild(hl);

      var out = document.createElement("div");
      out.className = "dang-repl-out";
      renderReplOutput(out, res);

      entry.appendChild(code);
      entry.appendChild(out);
      transcript.appendChild(entry);
      // Keep the live input in view as the transcript grows.
      input.scrollIntoView({ block: "nearest" });
      return entry;
    }

    // Command history: submitted sources, newest last. historyIndex points at
    // the recalled entry; history.length means the live draft being typed.
    var history = [];
    var historyIndex = 0;
    var draft = "";
    function recall(val) {
      input.value = val;
      rehighlight();
      autosize();
      input.selectionStart = input.selectionEnd = val.length;
    }

    var running = false;
    function evalEntry() {
      if (running) return;
      var src = input.value.replace(/\s+$/, "");
      if (!src) return;
      if (history[history.length - 1] !== src) history.push(src);
      historyIndex = history.length;
      draft = "";
      running = true;
      runBtn.disabled = true;
      input.disabled = true;
      var pending = appendEntry(src, { ok: true, value: "", output: "" });
      var pendingOut = pending.querySelector(".dang-repl-out");
      pendingOut.classList.remove("is-empty");
      pendingOut.textContent = "Running…";
      // Clear the input now that the source is captured and shown in the
      // transcript, rather than waiting for the (possibly slow) eval to finish —
      // the prompt shouldn't keep showing what's already running.
      input.value = "";
      rehighlight();
      autosize();
      loadDang()
        .then(function (dang) {
          var res = dang.replEval(sessionId, src);
          renderReplOutput(pendingOut, res);
        })
        .catch(function (err) {
          renderReplOutput(pendingOut, {
            ok: false, stage: "", value: "", output: "",
            error: "Failed to load REPL: " + (err && err.message ? err.message : err),
          });
        })
        .then(function () {
          running = false;
          runBtn.disabled = false;
          input.disabled = false;
          input.focus();
        });
    }

    input.addEventListener("keydown", function (e) {
      if (e.key === "Tab") {
        e.preventDefault();
        var s = input.selectionStart, en = input.selectionEnd;
        input.value = input.value.slice(0, s) + "  " + input.value.slice(en);
        input.selectionStart = input.selectionEnd = s + 2;
        rehighlight();
        autosize();
        return;
      }
      if (e.key === "ArrowUp" && !e.shiftKey && !e.metaKey && !e.ctrlKey && !e.altKey) {
        // Recall older history — but only from the first line, so multi-line
        // editing still moves the caret up a line as usual.
        if (input.value.slice(0, input.selectionStart).indexOf("\n") !== -1) return;
        if (historyIndex > 0) {
          if (historyIndex === history.length) draft = input.value;
          historyIndex--;
          e.preventDefault();
          recall(history[historyIndex]);
        }
        return;
      }
      if (e.key === "ArrowDown" && !e.shiftKey && !e.metaKey && !e.ctrlKey && !e.altKey) {
        // Walk back toward the live draft, only from the last line.
        if (input.value.slice(input.selectionEnd).indexOf("\n") !== -1) return;
        if (historyIndex < history.length) {
          historyIndex++;
          e.preventDefault();
          recall(historyIndex === history.length ? draft : history[historyIndex]);
        }
        return;
      }
      if (e.key === "Enter") {
        // Shift+Enter: force a newline (continuation). Ctrl/Cmd+Enter: force
        // run. Bare Enter: run when the input looks complete, else newline.
        if (e.shiftKey) return; // default inserts the newline
        if (e.metaKey || e.ctrlKey || bracketsBalanced(input.value)) {
          e.preventDefault();
          evalEntry();
        }
      }
    });

    runBtn.addEventListener("click", evalEntry);
    resetBtn.addEventListener("click", function () {
      // Drop the persistent session's state. Only touch the module if it's
      // already loaded — a reset before the first Run has nothing to clear and
      // shouldn't pull the wasm down early.
      if (window.dangReady) {
        loadDang().then(function (dang) { dang.replReset(sessionId); });
      }
      transcript.innerHTML = "";
      history = [];
      historyIndex = 0;
      draft = "";
      input.value = seedSource;
      input.disabled = false;
      rehighlight();
      autosize();
      input.focus();
    });
  }

  // A lazy REPL — used by the stdlib reference, one per builtin — stays a
  // static, highlighted snippet (its fallback) until the reader clicks Run.
  // Only then does it become a live REPL (enhanceRepl) seeded with the example,
  // which it evaluates once. Deferring keeps a page full of examples cheap: no
  // textareas or wasm until something is actually run.
  function enhanceLazyRepl(container) {
    var fallback = container.querySelector(".dang-repl-fallback");
    if (!fallback) return;

    var bar = document.createElement("div");
    bar.className = "stdlib-example-bar";
    var label = document.createElement("span");
    label.className = "stdlib-example-label";
    label.textContent = "Example";
    var spacer = document.createElement("span");
    spacer.style.flex = "1";
    var runBtn = document.createElement("button");
    runBtn.className = "dang-playground-btn dang-playground-run";
    runBtn.type = "button";
    runBtn.textContent = "Run ▶";
    bar.appendChild(label);
    bar.appendChild(spacer);
    bar.appendChild(runBtn);
    container.appendChild(bar);

    // Warm the (shared, cached) tree-sitter highlighter on intent, so it's
    // ready by the time the click lands. Without this the lazy example is the
    // first thing on a stdlib page to load tree-sitter, and enhanceRepl below
    // builds *and* runs the seed synchronously — before highlighting is ready —
    // so the first transcript entry would paint plain. Still lazy: nothing
    // loads on mere page load, only once the reader reaches for Run.
    var warmed = false;
    function warm() {
      if (warmed) return;
      warmed = true;
      loadTreeSitter();
    }
    runBtn.addEventListener("pointerenter", warm);
    runBtn.addEventListener("focus", warm);

    runBtn.addEventListener("click", function () {
      // enhanceRepl reads the fallback for its seed, wipes the container, and
      // builds the live REPL; then we trigger its Run to show the result.
      enhanceRepl(container);
      var liveRun = container.querySelector(".dang-repl-run");
      if (liveRun) liveRun.click();
    });
  }

  // ── literate blocks ───────────────────────────────────────────────────────
  //
  // \dang-literate blocks (docs/go/literate.go) arrive with their output
  // already baked in at build time, so the page is complete without JS. The
  // enhancement makes them editable: every literate block on the page shares
  // one Dang environment, evaluated top to bottom — Run (or Ctrl/Cmd+Enter)
  // resets that shared session and replays the whole chain with the editors'
  // current contents, updating each block's output along the way. Editing a
  // block dims its output and every output below it until the next replay,
  // since anything downstream may depend on the edit.

  function enhanceLiterateChain(containers) {
    var sessionId = nextReplSession++;
    var chain = []; // { editor, out, runBtn } in document order

    var running = false;
    function runChain(origin) {
      if (running) return;
      running = true;
      chain.forEach(function (b) { b.runBtn.disabled = true; });
      if (origin) origin.runBtn.textContent = "Running…";
      loadDang()
        .then(function (dang) {
          dang.replReset(sessionId);
          var failed = false;
          chain.forEach(function (b) {
            if (failed) {
              // State below a failed block is unknowable; dim its last-known
              // output rather than pretend it still holds.
              b.out.classList.add("is-stale");
              return;
            }
            var source = b.editor.value.replace(/\s+$/, "");
            if (b.expectFailure) {
              // Expected-failure blocks (```dang-failure) evaluate against
              // throwaway forks of the session, so they never poison the
              // chain: the error is their output, and even an (unexpected)
              // success contributes no state.
              var fres = dang.literateFailEval(sessionId, source);
              if (fres.ok) {
                renderReplOutput(b.out, {
                  ok: false, stage: "", value: "", output: fres.output,
                  error: "expected this block to fail, but it succeeded" +
                    (fres.value !== "" ? " with => " + fres.value : ""),
                });
              } else {
                renderReplOutput(b.out, fres);
              }
              b.out.classList.remove("is-stale");
              return;
            }
            var res = dang.literateEval(sessionId, source);
            renderReplOutput(b.out, res);
            b.out.classList.remove("is-stale");
            if (!res.ok) failed = true;
          });
        })
        .catch(function (err) {
          var out = origin ? origin.out : chain[0].out;
          renderReplOutput(out, {
            ok: false, stage: "", value: "", output: "",
            error: "Failed to load: " + (err && err.message ? err.message : err),
          });
        })
        .then(function () {
          running = false;
          chain.forEach(function (b) {
            b.runBtn.disabled = false;
            b.runBtn.textContent = "Run ▶";
          });
        });
    }

    function build(container, index) {
      var fallback = container.querySelector(".dang-literate-fallback");
      if (!fallback) return;
      var seed = fallback.cloneNode(true);
      seed.querySelectorAll(".dang-fb").forEach(function (n) { n.remove(); });
      var source = seed.textContent.replace(/\s+$/, "");
      var seedCode = seed.querySelector("code");
      var seedHtml = seedCode ? seedCode.innerHTML : null;

      // Reuse the baked output element so the build-time results stay on
      // screen until the first replay; create one for output-less blocks.
      var out = container.querySelector(".dang-literate-out");
      if (!out) {
        out = document.createElement("div");
        out.className = "dang-literate-out is-empty";
        container.appendChild(out);
      }

      // Same overlay editor as the playground: transparent textarea over a
      // highlighted layer with identical metrics.
      var editorWrap = document.createElement("div");
      editorWrap.className = "dang-playground-editor";
      var highlight = document.createElement("pre");
      highlight.className = "dang-playground-highlight";
      highlight.setAttribute("aria-hidden", "true");
      var editor = document.createElement("textarea");
      editor.className = "dang-playground-input";
      editor.spellcheck = false;
      editor.setAttribute("autocomplete", "off");
      editor.setAttribute("autocapitalize", "off");
      editor.setAttribute("autocorrect", "off");
      // rows=1: a textarea defaults to two rows, and autosize can't shrink
      // below that (scrollHeight includes the rows-derived minimum), which
      // would render every single-line block two lines tall.
      editor.setAttribute("rows", "1");
      editor.value = source;
      editorWrap.appendChild(highlight);
      editorWrap.appendChild(editor);
      container.replaceChild(editorWrap, fallback);

      // Snapshot the build-time baked output so Reset can restore it verbatim.
      var bakedOutHtml = out.innerHTML;
      var bakedOutClass = out.className;

      var controls = document.createElement("div");
      controls.className = "dang-literate-controls";
      var resetBtn = document.createElement("button");
      resetBtn.className = "dang-playground-btn";
      resetBtn.type = "button";
      resetBtn.textContent = "Reset";
      resetBtn.title = "Restore the original snippet and its output";
      var runBtn = document.createElement("button");
      runBtn.className = "dang-playground-btn dang-playground-run";
      runBtn.type = "button";
      runBtn.textContent = "Run ▶";
      runBtn.title = "Run this snippet";
      controls.appendChild(resetBtn);
      controls.appendChild(runBtn);
      container.appendChild(controls);

      resetBtn.addEventListener("click", function () {
        editor.value = source;
        rehighlight();
        autosize();
        out.innerHTML = bakedOutHtml;
        out.className = bakedOutClass;
      });

      var entry = {
        editor: editor,
        out: out,
        runBtn: runBtn,
        expectFailure: container.hasAttribute("data-dang-literate-failure"),
      };
      runBtn.addEventListener("click", function () { runChain(entry); });

      function rehighlight() {
        highlight.innerHTML = highlightHtml(editor.value);
      }
      function autosize() { fitEditor(editor); }
      autosizers.push(autosize);
      if (seedHtml && !ts) {
        highlight.innerHTML = seedHtml;
      } else {
        rehighlight();
      }
      autosize();
      editor.addEventListener("input", function () {
        rehighlight();
        autosize();
        // This output and everything downstream may no longer match the code.
        for (var i = index; i < chain.length; i++) {
          chain[i].out.classList.add("is-stale");
        }
      });
      rehighlighters.push(rehighlight);
      loadTreeSitter().then(function () { rehighlight(); });

      editor.addEventListener("keydown", function (e) {
        if (e.key === "Tab") {
          e.preventDefault();
          var s = editor.selectionStart, en = editor.selectionEnd;
          editor.value = editor.value.slice(0, s) + "  " + editor.value.slice(en);
          editor.selectionStart = editor.selectionEnd = s + 2;
          rehighlight();
          autosize();
        }
        if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) {
          e.preventDefault();
          runChain(entry);
        }
      });

      chain.push(entry);
    }

    for (var i = 0; i < containers.length; i++) build(containers[i], chain.length);
  }

  // ── live web apps ─────────────────────────────────────────────────────────
  //
  // A \dang-app block (docs/go/app.go) is a web app's source and the app
  // running beneath it. The build bakes the app's first view into a frame
  // that runs nothing; once started (see start), the app runs in the wasm
  // as `dang serve --server` runs one (dangAppLoad, a pkg/web Visit), and
  // a fresh frame runs client.js in server mode, its posts
  // carried here by postMessage (window.dangEmbed, see frameDoc) and handed
  // to the wasm. The frame is sandboxed without allow-same-origin: it can
  // reach neither this page nor its storage, so each demo's storage is a
  // prefix of this page's localStorage, kept here.
  //
  // Editing the source loads it again after a pause: a version that checks
  // replaces the app (a new frame, the app started over, its Demo server's
  // data kept); one that doesn't shows its error, and the last version that
  // ran keeps running. Edits made while Dang is on its way load once, as they
  // are when it has come. Reset restores the source and forgets the demo's
  // server data and storage.

  var nextAppDemo = 0;
  var appAssets = null; // { client, style }, from the wasm
  var appFrames = new Map(); // frame window -> handler, for postMessage
  var appWarm = false; // an app has started: Dang has compiled HTML and Web
  var appAutostarts = []; // each demo's start-if-visible, run once warm

  window.addEventListener("message", function (e) {
    var handle = appFrames.get(e.source);
    if (handle && e.data && typeof e.data === "object") handle(e.data);
  });

  // Mirrors docs/go/app.go's appFrameStyle.
  var APP_FRAME_STYLE = "body{padding:1rem 1.25rem}";

  // The script a frame runs before client.js: window.dangEmbed posts what
  // client.js would send its server to this page, and answers it with what
  // comes back, and keeps the demo's storage, seeded from this page's (its
  // text escaped: a "<!--" or "</script" in it would upset the script's end).
  function frameShim(store) {
    return "(" + function (store) {
      var waiting = new Map();
      var seq = 0;
      var send = function (m) { parent.postMessage(m, "*"); };
      addEventListener("message", function (e) {
        var m = e.data;
        if (e.source !== parent || !m || m.type !== "reply") return;
        var resolve = waiting.get(m.seq);
        if (!resolve) return;
        waiting.delete(m.seq);
        resolve(new Response(m.body, { status: m.status, headers: { "Content-Type": "application/json" } }));
      });
      var items = new Map(Object.entries(store));
      window.dangEmbed = {
        fetch: function (url, init) {
          return new Promise(function (resolve) {
            var s = ++seq;
            waiting.set(s, resolve);
            send({ type: "post", seq: s, url: String(url), body: init && init.body });
          });
        },
        storage: {
          getItem: function (k) { return items.has(k) ? items.get(k) : null; },
          setItem: function (k, v) {
            v = String(v);
            items.set(k, v);
            send({ type: "save", key: k, value: v });
          },
        },
      };
      // An app may focus its elements while the reader is in it. One that does
      // so as it starts, as it does again at each edit, or whenever else the
      // reader is elsewhere, would take the keyboard from the code they write.
      [HTMLElement, SVGElement].forEach(function (type) {
        var focus = type.prototype.focus;
        type.prototype.focus = function () {
          if (document.hasFocus()) focus.apply(this, arguments);
        };
      });
      // The page sizes the frame to the app.
      var size = function () {
        send({ type: "height", height: Math.ceil(document.body.getBoundingClientRect().height) });
      };
      // By then client.js has run, and the app is there to use.
      addEventListener("DOMContentLoaded", function () {
        new ResizeObserver(size).observe(document.body);
        size();
        send({ type: "ready" });
      });
    }.toString() + ")(" + JSON.stringify(store).replace(/</g, "\\u003c") + ");";
  }

  // Inline scripts end at the first "</script", wherever it is.
  function inlineScript(src) {
    return "<script>" + src.replace(/<\/script/gi, "<\\/script") + "</" + "script>";
  }

  function escapeAttr(s) {
    return s.replace(/&/g, "&amp;").replace(/"/g, "&quot;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
  }

  // The page a frame shows: the app's view, as the server would serve it,
  // with the commands it starts with, and client.js.
  function frameDoc(res, store) {
    return "<!DOCTYPE html><html lang=\"en\"><head><meta charset=\"utf-8\">" +
      "<style>" + appAssets.style + APP_FRAME_STYLE + "</style>" +
      inlineScript(frameShim(store)) +
      "</head><body><div id=\"app\" data-visitor=\"demo\" data-initial-version=\"" + res.version + "\" data-commands=\"" + escapeAttr(res.commands) + "\">" +
      res.html + "</div>" + inlineScript(appAssets.client) + "</body></html>";
  }

  function enhanceApp(container, index) {
    var fallback = container.querySelector(".dang-app-fallback");
    var pane = container.querySelector(".dang-app-pane");
    if (!fallback || !pane) return;
    var seed = fallback.cloneNode(true);
    seed.querySelectorAll(".dang-fb").forEach(function (n) { n.remove(); });
    var source = seed.textContent.replace(/\s+$/, "") + "\n";
    var seedCode = seed.querySelector("code");
    var seedHtml = seedCode ? seedCode.innerHTML : null;
    var demoId = nextAppDemo++;
    var storePrefix = "dang-app:" + location.pathname + ":" + index + ":";
    // The frame on view: at first the build's, which runs nothing.
    var shown = pane.querySelector("iframe");

    // Editor: the playground's overlay editor, as tall as the app's code.
    var code = document.createElement("div");
    code.className = "dang-app-code";
    var editorWrap = document.createElement("div");
    editorWrap.className = "dang-playground-editor";
    var highlight = document.createElement("pre");
    highlight.className = "dang-playground-highlight";
    highlight.setAttribute("aria-hidden", "true");
    var editor = document.createElement("textarea");
    editor.className = "dang-playground-input";
    editor.spellcheck = false;
    editor.setAttribute("autocomplete", "off");
    editor.setAttribute("autocapitalize", "off");
    editor.setAttribute("autocorrect", "off");
    editor.setAttribute("rows", "1");
    editor.setAttribute("aria-label", "The app's source: edit it to run it again");
    editor.value = source;
    editorWrap.appendChild(highlight);
    editorWrap.appendChild(editor);
    code.appendChild(editorWrap);

    var errors = document.createElement("div");
    errors.className = "dang-playground-output is-empty";

    var bar = document.createElement("div");
    bar.className = "dang-app-bar";
    var state = document.createElement("span");
    state.className = "dang-app-state";
    var resetBtn = document.createElement("button");
    resetBtn.className = "dang-playground-btn";
    resetBtn.type = "button";
    resetBtn.textContent = "Reset";
    resetBtn.title = "Restore the code, and start the app and its server over";
    bar.appendChild(state);
    bar.appendChild(resetBtn);

    var log = document.createElement("div");
    log.className = "dang-app-log is-empty";
    log.setAttribute("aria-label", "What the app printed, and the requests its GraphQL server took");

    fallback.replaceWith(code);
    container.insertBefore(errors, pane);
    container.insertBefore(bar, pane);
    container.appendChild(log);

    function rehighlight() { highlight.innerHTML = highlightHtml(editor.value); }
    function autosize() { fitEditor(editor); }
    autosizers.push(autosize);
    if (seedHtml && !ts) highlight.innerHTML = seedHtml;
    else rehighlight();
    autosize();
    rehighlighters.push(rehighlight);
    loadTreeSitter().then(rehighlight);

    var dang = null;
    var lines = [];
    function note(text) {
      if (!text) return;
      lines = lines.concat(text.replace(/\n+$/, "").split("\n")).slice(-8);
      log.textContent = lines.join("\n");
      log.classList.remove("is-empty");
    }
    // The errors to show: the code's (an edit that doesn't load), until the
    // code loads, and the running app's (a step of it that failed), until
    // its next step goes well. The app's shows over the code's while both
    // stand.
    var codeError = null;
    var appError = null;
    function showErrors() {
      var msg = appError || codeError;
      errors.innerHTML = "";
      if (!msg) {
        errors.className = "dang-playground-output is-empty";
        return;
      }
      errors.className = "dang-playground-output is-error";
      var line = document.createElement("div");
      line.className = "dang-playground-error";
      line.textContent = msg;
      errors.appendChild(line);
    }

    function storeSnapshot() {
      var store = {};
      try {
        for (var i = 0; i < localStorage.length; i++) {
          var k = localStorage.key(i);
          if (k.indexOf(storePrefix) === 0) store[k.slice(storePrefix.length)] = localStorage.getItem(k);
        }
      } catch (e) { /* no storage: the demo starts with none */ }
      return store;
    }
    function forgetStore() {
      try {
        Object.keys(storeSnapshot()).forEach(function (k) { localStorage.removeItem(storePrefix + k); });
      } catch (e) { /* nothing kept */ }
    }

    // What the frame posts: a post of client.js's, answered by the wasm as the
    // server would. One to /perform is only acknowledged: what the answer made
    // comes with the sync client.js asks for next.
    function post(m) {
      var res;
      try {
        res = dang.appPost(demoId, m.url, m.body);
      } catch (err) {
        res = { ok: false, error: String(err && err.message || err) };
      }
      note(res.log);
      if (res.ok) {
        // A sync, which follows every request, failed or not, is no step.
        if (appError && m.url.split("?")[0] !== "/sync") {
          appError = null;
          showErrors();
        }
        if (res.commands === undefined) return { status: 204, body: null };
        return { status: 200, body: JSON.stringify({ html: res.html, version: res.version, commands: JSON.parse(res.commands), unchanged: res.unchanged, reports: JSON.parse(res.reports) }) };
      }
      appError = "Runtime error: " + res.error;
      showErrors();
      return { status: 500, body: res.error };
    }

    // The frame of the version that runs, the last one mounted: the one on
    // view, or, until it is ready, one starting out of sight under it. Only
    // this one is heard: what an older one still sends isn't for this app.
    var live = null;

    // retire has what a frame sends unheard, and removes it unless it is on
    // view, where it stays until another is.
    function retire() {
      if (!live) return;
      appFrames.delete(live.contentWindow);
      if (live !== shown) live.remove();
      live = null;
    }

    // mount starts the app res started in a fresh frame, which takes the
    // place of the one on view once it is ready, so the swap doesn't flash.
    function mount(res) {
      retire();
      var next = document.createElement("iframe");
      next.className = "dang-app-frame is-loading";
      next.title = "The app, running";
      next.setAttribute("sandbox", "allow-scripts allow-forms");
      next.style.height = shown.getBoundingClientRect().height + "px";
      // The document goes in before the frame does, so that its first load
      // is the app's, not about:blank's.
      next.srcdoc = frameDoc(res, storeSnapshot());
      pane.appendChild(next);
      live = next;
      var win = next.contentWindow;
      appFrames.set(win, function (m) {
        if (m.type === "post") {
          var reply = post(m);
          win.postMessage({ type: "reply", seq: m.seq, status: reply.status, body: reply.body }, "*");
        } else if (m.type === "save") {
          try { localStorage.setItem(storePrefix + m.key, m.value); } catch (e) { /* not kept */ }
        } else if (m.type === "height" && m.height > 0) {
          next.style.height = m.height + "px";
        } else if (m.type === "ready" && shown !== next) {
          shown.remove();
          shown = next;
          next.classList.remove("is-loading");
          next.classList.add("is-live");
        }
      });
    }

    function load() {
      clearTimeout(timer);
      var res;
      try {
        res = dang.appLoad(demoId, editor.value);
      } catch (err) {
        res = { ok: false, error: String(err && err.message || err) };
      }
      // What the edit did is the news, not the old app's error.
      appError = null;
      codeError = res.ok ? null : (STAGE_LABEL[res.stage] || "Error") + ": " + res.error;
      showErrors();
      if (res.ok) {
        pane.classList.remove("is-stale");
        state.textContent = "Running: edit the code to run it again";
        lines = [];
        log.textContent = "";
        log.classList.add("is-empty");
      }
      // What it printed, before it failed if it did.
      note(res.log);
      if (res.ok) {
        mount(res);
      } else {
        if (running) {
          pane.classList.add("is-stale");
          state.textContent = "Running the last version that ran";
        } else {
          state.textContent = "Not running";
        }
      }
      running = running || res.ok;
      if (res.ok && !appWarm) {
        appWarm = true;
        appAutostarts.forEach(function (f) { f(); });
      }
    }
    var running = false;

    // Whether the app has been asked to run: "idle" until it is, "starting"
    // until Dang is there and loads it, which takes the source as it is then,
    // and "started".
    var phase = "idle";
    var timer = null;
    function changed() {
      rehighlight();
      autosize();
      clearTimeout(timer);
      if (phase === "started") timer = setTimeout(load, 300);
      else start();
    }
    editor.addEventListener("input", changed);
    editor.addEventListener("keydown", function (e) {
      if (e.key === "Tab") {
        e.preventDefault();
        var s = editor.selectionStart, en = editor.selectionEnd;
        editor.value = editor.value.slice(0, s) + "  " + editor.value.slice(en);
        editor.selectionStart = editor.selectionEnd = s + 2;
        changed();
      }
      if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) {
        e.preventDefault();
        if (phase === "started") load();
        else start();
      }
    });
    resetBtn.addEventListener("click", function () {
      editor.value = source;
      rehighlight();
      autosize();
      forgetStore();
      if (phase !== "started") return;
      retire();
      dang.appReset(demoId);
      running = false;
      load();
    });

    // Starting the first app compiles the HTML and Web modules, which
    // holds the page for a few seconds: it waits to be asked (Run, or an
    // edit). Once Dang is warm, an app starts by itself as it nears the
    // viewport.
    var runBtn = document.createElement("button");
    runBtn.className = "dang-playground-btn dang-playground-run dang-app-run";
    runBtn.type = "button";
    runBtn.textContent = "Run ▶";
    runBtn.title = "Run the app in this page";
    runBtn.addEventListener("click", start);
    function idle(text) {
      phase = "idle";
      pane.appendChild(runBtn);
      pane.classList.add("is-idle");
      state.textContent = text;
    }
    idle("The app as it starts: Run runs it, or edit its code");

    function start() {
      if (phase !== "idle") return;
      phase = "starting";
      runBtn.remove();
      pane.classList.remove("is-idle");
      state.textContent = "Loading Dang…";
      loadDang()
        .then(function (d) {
          dang = d;
          if (!appAssets) appAssets = d.appAssets();
          state.textContent = appWarm ? "Starting…" : "Starting (the first app takes a few seconds)…";
          // Let the label paint before the load, which holds the page.
          setTimeout(function () {
            phase = "started";
            load();
          }, 30);
        })
        .catch(function (err) {
          idle("Failed to load: " + (err && err.message ? err.message : err));
        });
    }
    if ("IntersectionObserver" in window) {
      var visible = false;
      var io = new IntersectionObserver(function (entries) {
        visible = entries[entries.length - 1].isIntersecting;
        if (visible && appWarm) start();
      }, { rootMargin: "200px" });
      io.observe(container);
      appAutostarts.push(function () { if (visible) start(); });
    }
  }

  function init() {
    var apps = document.querySelectorAll("[data-dang-app]");
    for (var a = 0; a < apps.length; a++) enhanceApp(apps[a], a);
    var blocks = document.querySelectorAll("[data-dang-playground]");
    for (var i = 0; i < blocks.length; i++) enhance(blocks[i]);
    var repls = document.querySelectorAll("[data-dang-repl]");
    for (var j = 0; j < repls.length; j++) enhanceRepl(repls[j]);
    var lazies = document.querySelectorAll("[data-dang-repl-lazy]");
    for (var k = 0; k < lazies.length; k++) enhanceLazyRepl(lazies[k]);
    // Literate blocks replay as a chain (notebook semantics: one shared
    // session, top to bottom). By default the whole page is one chain; a
    // [data-dang-literate-chain] ancestor scopes an independent chain, so e.g.
    // each carousel slide replays on its own fresh session instead of being
    // folded into the page's chain.
    var lits = document.querySelectorAll("[data-dang-literate]");
    if (lits.length) {
      var groups = new Map(); // chain root (element or document) -> blocks
      for (var m = 0; m < lits.length; m++) {
        var root = lits[m].closest("[data-dang-literate-chain]") || document;
        if (!groups.has(root)) groups.set(root, []);
        groups.get(root).push(lits[m]);
      }
      groups.forEach(function (blocks) { enhanceLiterateChain(blocks); });
    }
  }

  // Capture any OAuth token handed back in the fragment before enhancing, so
  // the first paint of a GitHub block already reflects the signed-in state.
  ghCaptureToken();

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", init);
  } else {
    init();
  }
})();
