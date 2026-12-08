import { minimalSetup } from "codemirror";
import { EditorView, keymap, lineNumbers } from "@codemirror/view";
import { EditorState, Compartment } from "@codemirror/state";
import { indentWithTab } from "@codemirror/commands";
import { StreamLanguage } from "@codemirror/language";
import { oneDark } from "@codemirror/theme-one-dark";

import { python } from "@codemirror/lang-python";
import { cpp } from "@codemirror/lang-cpp";
import { rust } from "@codemirror/lang-rust";
import { go } from "@codemirror/lang-go";
import { javascript } from "@codemirror/lang-javascript";
import { json } from "@codemirror/lang-json";
import { css } from "@codemirror/lang-css";
import { html } from "@codemirror/lang-html";
import { yaml } from "@codemirror/lang-yaml";
import { shell } from "@codemirror/legacy-modes/mode/shell";
import { powerShell as powershell } from "@codemirror/legacy-modes/mode/powershell";
import { toml } from "@codemirror/legacy-modes/mode/toml";

const LANGS = [
  { id: "plain", label: "Plain text" },
  { id: "python", label: "Python" },
  { id: "cpp", label: "C / C++" },
  { id: "rust", label: "Rust" },
  { id: "go", label: "Go" },
  { id: "javascript", label: "JavaScript / TypeScript" },
  { id: "json", label: "JSON" },
  { id: "shell", label: "Shell / Bash" },
  { id: "powershell", label: "PowerShell" },
  { id: "html", label: "HTML" },
  { id: "css", label: "CSS" },
  { id: "toml", label: "TOML" },
  { id: "yaml", label: "YAML" },
];

function langExt(id) {
  switch (id) {
    case "python": return python();
    case "cpp": return cpp();
    case "rust": return rust();
    case "go": return go();
    case "javascript": return javascript();
    case "json": return json();
    case "shell": return StreamLanguage.define(shell);
    case "powershell": return StreamLanguage.define(powershell);
    case "html": return html();
    case "css": return css();
    case "toml": return StreamLanguage.define(toml);
    case "yaml": return yaml();
    default: return [];
  }
}

const THEME = EditorView.theme({
  "&": { height: "100%", fontSize: "13px", backgroundColor: "transparent" },
  ".cm-scroller": {
    fontFamily: 'ui-monospace, "Cascadia Code", "JetBrains Mono", Consolas, monospace',
    lineHeight: "1.62",
  },
  ".cm-content": { padding: "10px 0" },
  ".cm-gutters": { borderRight: "1px solid rgba(255,255,255,.06)" },
  "&.cm-focused": { outline: "none" },
});

function create(opts) {
  const o = opts || {};
  const parent = o.parent;
  const langComp = new Compartment();
  const roComp = new Compartment();
  let readOnly = false;
  let saveFn = o.onSave || null;
  let changeFn = o.onChange || null;
  let langId = o.lang || "plain";
  let lineOffset = Number(o.lineOffset) || 1;
  let lineSep = o.lineSep === "crlf" ? "\r\n" : "\n";

  const saveBinding = keymap.of([
    {
      key: "Mod-s",
      preventDefault: true,
      run() {
        if (saveFn) saveFn();
        return true;
      },
    },
  ]);

  function extensions() {
    return [
      minimalSetup,
      EditorState.lineSeparator.of(lineSep),
      lineNumbers({ formatNumber: (n) => String(lineOffset + n - 1) }),
      langComp.of(langExt(langId)),
      roComp.of(EditorView.editable.of(!readOnly)),
      oneDark,
      THEME,
      saveBinding,
      keymap.of([indentWithTab]),
      EditorView.updateListener.of((u) => {
        if (u.docChanged && changeFn) changeFn(u.state.doc.toString());
      }),
    ];
  }

  function stateFor(doc) {
    return EditorState.create({ doc: doc || "", extensions: extensions() });
  }

  const view = new EditorView({ state: stateFor(o.doc || ""), parent });

  return {
    view,
    langs: LANGS,
    langId: () => langId,
    getDoc: () => view.state.doc.toString(),
    setDoc(text, offset, eol) {
      if (offset != null) lineOffset = Number(offset) || 1;
      if (eol) lineSep = eol === "crlf" ? "\r\n" : "\n";
      view.setState(stateFor(text));
    },
    setLang(id) {
      langId = id;
      view.dispatch({ effects: langComp.reconfigure(langExt(id)) });
    },
    setHandlers(fns) {
      if (fns && typeof fns.onSave === "function") saveFn = fns.onSave;
      if (fns && typeof fns.onChange === "function") changeFn = fns.onChange;
    },
    setReadOnly(v) {
      readOnly = !!v;
      view.dispatch({ effects: roComp.reconfigure(EditorView.editable.of(!readOnly)) });
    },
    focus: () => view.focus(),
    measure: () => view.requestMeasure(),
    destroy: () => view.destroy(),
  };
}

window.She11CM = { create, langs: LANGS };
