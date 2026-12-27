// Hydrates a directory server page: pulls the same server from this browser
// through pull.wasm and swaps the snapshot for the result. Every failure
// leaves the dated snapshot in place and says why, so the page never ends
// emptier than the static HTML it shipped with. See docs/directory.md.
(function () {
  "use strict";
  var root = document.getElementById("page");
  if (!root || !root.dataset.hydrate) return;
  var status = document.getElementById("live-status");
  var base = new URL(".", document.currentScript.src).href;
  var snapshot = root.dataset.snapshotLabel;

  function keep(why) {
    status.dataset.state = "snapshot";
    status.textContent = "Snapshot of " + snapshot + ". " + why;
  }

  function loadScript(src) {
    return new Promise(function (resolve, reject) {
      var s = document.createElement("script");
      s.src = src;
      s.onload = resolve;
      s.onerror = function () { reject(new Error("could not load " + src)); };
      document.head.appendChild(s);
    });
  }

  async function instantiate(go) {
    var url = base + "pull.wasm";
    try {
      return await WebAssembly.instantiateStreaming(fetch(url), go.importObject);
    } catch (e) {
      // A host that serves .wasm without its MIME type fails streaming only.
      var res = await fetch(url);
      if (!res.ok) throw new Error("pull.wasm answered HTTP " + res.status);
      return await WebAssembly.instantiate(await res.arrayBuffer(), go.importObject);
    }
  }

  function cell(tag, text, cls) {
    var td = document.createElement(tag);
    td.textContent = text;
    if (cls) td.className = cls;
    return td;
  }

  function render(report) {
    var hint = function (t) { return t.readOnlyHint === undefined ? "undeclared" : (t.readOnlyHint ? "read-only" : "mutating"); };
    var tbody = document.getElementById("tools");
    var rows = report.tools.map(function (t) {
      var tr = document.createElement("tr");
      tr.appendChild(cell("td", t.name, "name"));
      tr.appendChild(cell("td", hint(t), "hint-" + hint(t)));
      tr.appendChild(cell("td", t.allowed ? "yes" : "no"));
      tr.appendChild(cell("td", t.description || "", "desc"));
      return tr;
    });
    tbody.replaceChildren.apply(tbody, rows);
    var count = function (h) { return report.tools.filter(function (t) { return hint(t) === h; }).length; };
    document.getElementById("n-tools").textContent = report.tools.length;
    document.getElementById("n-read").textContent = count("read-only");
    document.getElementById("n-write").textContent = count("mutating");
    document.getElementById("n-silent").textContent = count("undeclared");
    document.getElementById("n-allowed").textContent = report.allowed;
    document.getElementById("kdl").textContent = report.guardfile;
    var link = document.getElementById("kdl-file");
    link.href = URL.createObjectURL(new Blob([report.guardfile], { type: "text/plain" }));
  }

  async function hydrate() {
    if (root.dataset.browser !== "allowed") {
      keep("This server does not permit browser clients (" + root.dataset.browser.replace(/^blocked: /, "") + ").");
      return;
    }
    if (!window.WebAssembly) { keep("This browser has no WebAssembly."); return; }
    status.textContent = "Snapshot of " + snapshot + ". Pulling live from your browser...";
    try {
      await loadScript(base + "wasm_exec.js");
      var go = new Go();
      var result = await instantiate(go);
      go.run(result.instance);
      var report = JSON.parse(await window.mcpBeaverPull(root.dataset.target, root.dataset.scope));
      render(report);
      status.dataset.state = "live";
      status.textContent = "Live: pulled from your browser at " + new Date(report.pulled_at).toUTCString() + ".";
    } catch (e) {
      keep("The live pull failed: " + (e && e.message ? e.message : e) + ".");
    }
  }

  var start = window.requestIdleCallback || function (f) { return setTimeout(f, 200); };
  start(hydrate);
})();
