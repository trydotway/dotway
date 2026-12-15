import { build } from "esbuild";
import { cp, mkdir, rm, writeFile } from "node:fs/promises";

const dev = process.env.DOTWAY_DEV === "1";
await rm("dist", { recursive: true, force: true });
await mkdir("dist/assets", { recursive: true });
await cp("public", "dist", { recursive: true });

await build({
  entryPoints: ["src/main.ts"],
  bundle: true,
  format: "esm",
  platform: "browser",
  target: ["chrome105", "safari16", "firefox115"],
  outdir: "dist/assets",
  entryNames: "app",
  assetNames: "asset-[hash]",
  minify: !dev,
  sourcemap: dev,
  legalComments: "none",
  logLevel: "info"
});

await writeFile(
  "dist/index.html",
  `<!doctype html>
<html lang="en">
<head>
  <meta charset="UTF-8" />
  <meta name="viewport" content="width=device-width,initial-scale=1.0" />
  <meta name="color-scheme" content="dark light" />
  <link rel="stylesheet" href="/assets/app.css" />
  <title>Dotway</title>
</head>
<body>
  <div id="app"></div>
  <script type="module" src="/assets/app.js"></script>
</body>
</html>
`
);
