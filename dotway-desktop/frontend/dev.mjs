import { context } from "esbuild";
import { cp, mkdir, rm, writeFile } from "node:fs/promises";

const args = process.argv.slice(2);
const portIndex = args.indexOf("--port");
const parsed = portIndex >= 0 ? Number(args[portIndex + 1]) : 9245;
const port = Number.isInteger(parsed) && parsed > 0 && parsed < 65536 ? parsed : 9245;

await rm("dist", { recursive: true, force: true });
await mkdir("dist/assets", { recursive: true });
await cp("public", "dist", { recursive: true });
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

const ctx = await context({
  entryPoints: ["src/main.ts"],
  bundle: true,
  format: "esm",
  platform: "browser",
  target: ["chrome105", "safari16", "firefox115"],
  outdir: "dist/assets",
  entryNames: "app",
  sourcemap: true,
  logLevel: "info"
});
await ctx.watch();
const server = await ctx.serve({ servedir: "dist", host: "127.0.0.1", port });
console.log(`Dotway UI dev server: http://${server.host}:${server.port}`);
