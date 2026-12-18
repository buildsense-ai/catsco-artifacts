#!/usr/bin/env node
// Self-contained cross-platform CLI bootstrap for this Skill package.
// Downloads the matching artifact-cli binary ONLY into this Skill's local bin/ directory.

import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const DEFAULT_SERVER_URL = "https://artifacts.catsco.cc:18443";

function resolveOS(raw) {
  const val = (raw || process.platform).toLowerCase();
  if (val.startsWith("linux")) return { os: "linux", ext: "" };
  if (val.startsWith("darwin")) return { os: "darwin", ext: "" };
  if (
    val === "win32" ||
    val.startsWith("windows") ||
    val.startsWith("mingw") ||
    val.startsWith("msys") ||
    val.startsWith("cygwin")
  ) {
    return { os: "windows", ext: ".exe" };
  }
  console.error(`ensure-cli: unsupported operating system: ${raw || process.platform}`);
  process.exit(1);
}

function resolveArch(raw) {
  const val = (raw || process.arch).toLowerCase();
  if (val === "x64" || val === "x86_64" || val === "amd64") return "amd64";
  if (val === "arm64" || val === "aarch64") return "arm64";
  console.error(`ensure-cli: unsupported CPU architecture: ${raw || process.arch}`);
  process.exit(1);
}

function isUsableBinary(binPath, isWindows) {
  try {
    const stat = fs.statSync(binPath);
    if (!stat.isFile() || stat.size === 0) return false;
    fs.accessSync(binPath, isWindows ? fs.constants.F_OK : fs.constants.X_OK);
    return true;
  } catch {
    return false;
  }
}

async function main() {
  const scriptDir = path.dirname(fileURLToPath(import.meta.url));
  const skillDir = path.resolve(scriptDir, "..");
  const binDir = path.join(skillDir, ".cache", "bin");

  const { os, ext } = resolveOS(process.env.ARTIFACT_CLI_OS);
  const arch = resolveArch(process.env.ARTIFACT_CLI_ARCH);

  const binPath = path.join(binDir, `artifact-cli${ext}`);
  const assetName = `artifact-cli-${os}-${arch}${ext}`;
  const forceDownload = process.env.ARTIFACT_CLI_FORCE_DOWNLOAD === "1";

  if (!forceDownload && isUsableBinary(binPath, os === "windows")) {
    process.stdout.write(`${binPath}\n`);
    return;
  }

  const rawServer =
    (process.argv[2] && process.argv[2].trim()) ||
    (process.env.ARTIFACT_SERVER_URL && process.env.ARTIFACT_SERVER_URL.trim()) ||
    (process.env.ARTIFACT_SERVER && process.env.ARTIFACT_SERVER.trim()) ||
    DEFAULT_SERVER_URL;
  const serverUrl = rawServer.replace(/\/+$/, "");
  const downloadUrl = `${serverUrl}/dl/${assetName}`;

  fs.mkdirSync(binDir, { recursive: true });
  const tmpPath = `${binPath}.tmp.${process.pid}`;

  try {
    const res = await fetch(downloadUrl, { redirect: "follow" });
    if (!res.ok) {
      throw new Error(`HTTP ${res.status} ${res.statusText}`);
    }
    const buf = Buffer.from(await res.arrayBuffer());
    if (buf.length === 0) {
      throw new Error("downloaded binary is empty");
    }
    fs.writeFileSync(tmpPath, buf);
    if (os !== "windows") {
      fs.chmodSync(tmpPath, 0o755);
    }
    fs.renameSync(tmpPath, binPath);
    process.stdout.write(`${binPath}\n`);
  } catch (err) {
    try {
      fs.rmSync(tmpPath, { force: true });
    } catch {
      // ignore cleanup errors
    }
    console.error(`ensure-cli: failed to download ${downloadUrl}: ${err instanceof Error ? err.message : String(err)}`);
    process.exit(1);
  }
}

await main();
