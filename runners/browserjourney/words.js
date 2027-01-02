// Finds the one element of kind "field" or "button or link" that people would
// call `words`. Returns {el, name, byWords} or {why}. runners/journey/words.go
// applies the same rules to raw HTML; keep the two in step
// (test/e2e/words_test.go runs every case through both).
(function (kind, words) {
	const q = s => JSON.stringify(s);
	const tidy = s => (s || "").replace(/\s+/g, " ").replace(/^[ :*]+|[ :*]+$/g, "");
	const same = (a, b) => tidy(a).toLowerCase() === tidy(b).toLowerCase();
	const visible = el => el.getClientRects().length > 0 && getComputedStyle(el).visibility === "visible";
	const list = names => {
		const all = [...new Set(names)];
		const out = all.slice(0, 15).map(n => [...n].length > 40 ? [...n].slice(0, 40).join("") + "…" : n);
		if (all.length > 15) out.push("…");
		return out.join(", ") || "none";
	};
	const text = (root, label) => {
		let out = "";
		const walk = n => {
			if (n.nodeType === Node.TEXT_NODE) { out += n.data; return; }
			if (n.nodeType !== Node.ELEMENT_NODE) return;
			if (n.matches("select, textarea, script, style, template, noscript") || (label && n.matches("button"))) return;
			const style = getComputedStyle(n);
			if (style.display === "none" || style.visibility === "hidden") return;
			const space = style.display.startsWith("inline") || style.display === "contents" ? "" : " ";
			out += space;
			n.childNodes.forEach(walk);
			out += space;
		};
		root.childNodes.forEach(walk);
		return tidy(out);
	};
	const attr = (el, name) => el.getAttribute(name) || "";
	const field = kind === "field";
	const names = el => {
		const out = field ? [...(el.labels || [])].map(l => text(l, true)) : [text(el, false)];
		out.push(attr(el, "aria-labelledby").split(/\s+/).filter(Boolean)
			.map(id => document.getElementById(id)).filter(Boolean).map(e => text(e, true)).join(" "));
		out.push(attr(el, "aria-label"));
		if (field) out.push(attr(el, "placeholder"));
		else {
			if (el.tagName === "INPUT") out.push(el.value || (el.type === "submit" && !el.hasAttribute("value") ? "Submit" : ""), attr(el, "alt"));
			el.querySelectorAll("img").forEach(i => out.push(attr(i, "alt")));
		}
		return out.map(tidy).filter(Boolean);
	};
	const css = field
		? "select, textarea, input:not([type=hidden], [type=submit], [type=button], [type=image], [type=reset], [type=checkbox], [type=radio], [type=file])"
		: "a[href], button, input[type=submit], input[type=button], input[type=image], input[type=reset], [role=button], [role=link], [role=tab], [role=menuitem]";
	const offered = [];
	let found = [...document.querySelectorAll(css)].filter(visible).filter(el => {
		const all = names(el);
		if (all.length) offered.push(all[0]);
		return all.some(n => same(n, words));
	});
	found = found.filter(el => !found.some(o => o !== el && o.contains(el)));
	// Several links to one place are one choice.
	const one = found.length === 1 || (found.length > 1 && found.every(el => el.tagName === "A" && el.href === found[0].href));
	if (one) {
		const el = found[0];
		return {
			el, name: q(words),
			// The value of the dropdown option with this visible text or value.
			option(want) {
				const o = [...el.options].find(o => o.value === want || same(text(o, false), want));
				return o ? { value: o.value } : { why: `${q(words)} has no option ${q(want)}. It has: ${list([...el.options].map(o => text(o, false)))}` };
			},
		};
	}
	if (!found.length) return { why: `no ${kind} called ${q(words)}. This page has: ${list(offered)}` };
	return { why: `${found.length} ${field ? "fields" : "buttons or links"} are called ${q(words)}, use a selector to pick one` };
})
