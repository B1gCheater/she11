# WebUI editor bundle (CodeMirror 6)

`src/commander/webassets/vendor/cm6/editor.js` is a prebuilt IIFE bundle that
the WebUI loads lazily the first time someone opens the text editor. It is
committed, so building she11 never needs Node or npm.

The bundle exposes `window.She11CM` with `create()` / `langs`; `entry.js` is
the single source of truth for the editor facade and the bundled languages.

## Rebuild

```bash
cd tools/cm6
npm ci
npm run build
```

Requires Node 18+ (only for changing the bundle, not for building she11).
Built languages: plain, Python, C/C++, Rust, Go, JavaScript/TypeScript, JSON,
Shell, PowerShell, HTML, CSS, TOML, YAML.
