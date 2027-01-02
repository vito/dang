
// ---- planned HTML ----
// $planned makes the class of the elements whose calls jsgen_html.go compiled to
// a plan: an Element holding what the call was passed, in slots, that makes the
// call only once something reads what it hasn't at hand, and keeps what that made
// in $whole, until the page (see client.js) needs it no longer.
function $planned(Element) {
  function View(plan, slots) {
    this.$plan = plan;
    this.$slots = slots;
    this.$whole = null;
  }
  const whole = (v) => (v.$whole ??= v.$plan.make(v.$slots));
  const props = {};
  for (const f of [...Element.$fields, "$targs", "$floats", "$shapes", "$made"]) props[f] = { get() { return whole(this)[f]; } };
  // What an element is matched by is known without it.
  props.tag = { get() { return this.$plan.tag; } };
  props.key = { get() { const { key } = this.$plan; return typeof key === "number" ? this.$slots[key] ?? null : key; } };
  View.prototype = Object.create(Element.prototype, props);
  View.prototype.$clone = function () { return whole(this).$clone(); };
  return View;
}
