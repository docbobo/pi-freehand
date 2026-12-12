# Tokyo Night for PiG

The four [Tokyo Night](https://github.com/folke/tokyonight.nvim) themes from
[`@wierdbytes/pi-tokyo-night`](https://github.com/wierdbytes/pi-wierd-stuff/tree/master/packages/tokyo-night),
packaged as a PiG Go extension.

| Theme name          | Variant | Background | Appearance |
| ------------------- | ------- | ---------- | ---------- |
| `tokyo-night`       | Night   | `#1a1b26`  | dark       |
| `tokyo-night-storm` | Storm   | `#24283b`  | dark       |
| `tokyo-night-moon`  | Moon    | `#222436`  | dark       |
| `tokyo-night-day`   | Day     | `#e1e2e7`  | light      |

Each theme maps the canonical folke palette to all 51 required PiG color roles.
The JSON files under [`assets/themes/`](./assets/themes/) are byte-for-byte copies of the
upstream package.

## How it works

PiG loads themes as JSON resources, not as extension capabilities. This
extension embeds the four theme files and, on session start, copies any missing
files into `<config root>/agent/themes/` (normally `~/.pig/agent/themes/`).
It does not overwrite a theme file you have customized; `/tokyo-night install`
refreshes all four files from the bundled copies.

If settings already select a Tokyo Night variant, the extension restores it on
first launch after installing the files. It leaves a different active theme
alone.

## Usage

```text
/tokyo-night                 choose a variant interactively
/tokyo-night storm           apply Storm
/tokyo-night day             apply Day
/tokyo-night list            list the variants
/tokyo-night current         show the active theme
/tokyo-night install         reinstall the bundled files and reload resources
```

The full names (`tokyo-night-storm`, etc.) and short names (`night`, `storm`,
`moon`, `day`) are both accepted. After installation the themes also appear in
`/settings` → Theme.

To select a theme without the command:

```json
{ "theme": "tokyo-night-storm" }
```

## Build

```bash
pig install ./tokyo-night --validate-only --json
```

## Credits

Theme palettes and JSON data come from
[`@wierdbytes/pi-tokyo-night`](https://github.com/wierdbytes/pi-wierd-stuff/tree/master/packages/tokyo-night),
licensed MIT. Original palette by
[folke/tokyonight.nvim](https://github.com/folke/tokyonight.nvim).
