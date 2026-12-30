#!/usr/bin/env python3
"""Opt-in Docker checks with synthetic files and optional public lockfiles."""

from pathlib import Path
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]


def main():
    included = {
        "server/cmd/homebox/main.go",
        "server/internal/offlineprojection/offline-projection.schema.json",
        "server/migrations/0001.sql",
        "web/package.json",
        "web/package-lock.json",
        "web/src/app.tsx",
        "web/public/icons/homebox-180.png",
        "web/public/icons/homebox-192.png",
        "web/public/icons/homebox-512.png",
    }
    excluded = {
        ".env", "CLAUDE.md", "dev/notes.txt", "web/.npmrc", "web/.env.local",
        "web/src/credentials.json", "web/src/secrets.json", "web/src/image.jpeg",
        "web/public/owner-reset.txt", "server/internal/bootstrap.token",
        "web/src/private.png", "web/src/private.webp", "web/public/icons/private.png",
        "web/node_modules/package/index.js", "web/dist/index.html", "web/test-results/result.txt",
        "server/internal/.env", "server/internal/private.key", "server/internal/private.pem",
        "server/internal/private.sqlite", "server/internal/testdata/photo.png", "server/cmd/id_rsa",
        "server/internal/backup.tar.gpg", "web/src/checkpoint.sqlite.tar.gpg",
        "server/internal/.homebox-recovery/recovered/objects/sha256-test", "web/src/fixture.media/objects/sha256-test",
        "server/internal/.gallerygo/recovered/objects/sha256-test", "web/src/.gallerygo/partial/private",
    }
    with tempfile.TemporaryDirectory(prefix="homebox-context-check-") as directory:
        root = Path(directory)
        context, output = root / "context", root / "output"
        context.mkdir()
        (context / ".dockerignore").write_text((ROOT / ".dockerignore").read_text())
        (context / "Dockerfile").write_text("FROM scratch\nCOPY . /probe/\n")
        for relative in included | excluded:
            target = context / relative
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text("synthetic fixture\n")
        result = subprocess.run(
            ["docker", "build", "--output", f"type=local,dest={output}", str(context)],
            capture_output=True, text=True, timeout=90, check=False,
        )
        if result.returncode:
            raise RuntimeError(f"synthetic context build failed: {result.stderr[-2000:]}")
        for relative in sorted(included):
            if not (output / "probe" / relative).is_file():
                raise AssertionError(f"required synthetic source excluded: {relative}")
        for relative in sorted(excluded):
            if (output / "probe" / relative).exists():
                raise AssertionError(f"synthetic private file reached build context: {relative}")
        print("PASS: required source included and common private/generated files excluded")
        print("LIMITATION: unknown filenames inside allowed source directories still require review")


def check_empty_dependencies():
    # Exercise the real dependency steps, not a stub Dockerfile. Do not pass
    # the working tree, user configuration or a personal cache to BuildKit.
    with tempfile.TemporaryDirectory(prefix="homebox-empty-deps-") as directory:
        root = Path(directory)
        source, deps = root / "source", root / "empty"
        for name in ("go", "npm"):
            (deps / name).mkdir(parents=True)
        for name in ("Dockerfile", ".dockerignore", "server/go.mod", "server/go.sum",
                     "web/package.json", "web/package-lock.json"):
            target = source / name
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes((ROOT / name).read_bytes())
        for stage, diagnostic in (("go-build", "reading file:///deps/go/"), ("web-build", "ENOTCACHED")):
            result = subprocess.run([
                "docker", "build", "--network=none", "--pull=false", "--progress=plain",
                "--build-arg", "OFFLINE=1", "--build-context", f"offline-deps={deps}",
                "--target", stage, "--output", "type=cacheonly", str(source),
            ], capture_output=True, text=True, timeout=90, check=False)
            if not result.returncode or diagnostic not in result.stderr:
                raise AssertionError(f"{stage} did not report the expected local dependency miss")
            print(f"PASS: {stage} rejected an empty offline dependency bundle")


if __name__ == "__main__":
    if sys.argv[1:] not in ([], ["--offline"]):
        raise SystemExit("usage: python tests/container_context.py [--offline]")
    main()
    if sys.argv[1:]:
        check_empty_dependencies()
