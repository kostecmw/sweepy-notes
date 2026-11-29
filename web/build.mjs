// Builds both sites into web/dist, which the Go binary embeds. The scripts have different names,
// because the service may serve both sites on one origin (CREATE_ACCESS=public).
import { build } from "esbuild";
import { cp, mkdir, rm } from "node:fs/promises";

process.chdir(import.meta.dirname);

for (const site of ["create", "public"]) {
  const out = `dist/${site}`;
  await rm(out, { recursive: true, force: true });
  await mkdir(out, { recursive: true });
  await cp(`static/${site}`, out, { recursive: true });
  for (const file of ["style.css", "icon.svg"]) {
    await cp(`static/${file}`, `${out}/${file}`);
  }
  await build({
    entryPoints: [`src/${site}.ts`],
    outfile: `${out}/${site === "create" ? "create" : "app"}.js`,
    bundle: true,
    format: "esm",
    target: "es2022",
    charset: "utf8",
  });
}
