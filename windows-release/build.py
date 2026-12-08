"""Build the Windows distribution from pinned AiSOC source and a verified asset bundle."""
import argparse
import hashlib
import json
from pathlib import Path
import re
import shutil
import subprocess
import tarfile
import tempfile
from urllib.request import urlopen

BASE = "c20e5510a179f6b64359279220838db23f59a41f"
PACKAGE = "AiSOC-Windows-v22.2.0"
ROOT = Path(__file__).resolve().parents[1]
MODULES = {
    "api": {
        "services/api/app/api/v1/endpoints/nl_query.py": "/app/app/api/v1/endpoints/nl_query.py",
        "services/api/app/services/lake_hunt.py": "/app/app/services/lake_hunt.py",
        "scripts/ensure_env.py": "/work/scripts/ensure_env.py",
        "scripts/check_env_placeholders.py": "/work/scripts/check_env_placeholders.py",
        "scripts/gate_toolkit.py": "/work/scripts/gate_toolkit.py",
        ".env.example": "/work/.env.example",
    },
    "agents": {
        "services/agents/app/api/copilot.py": "/app/app/api/copilot.py",
        "services/agents/app/api/hunt_search.py": "/app/app/api/hunt_search.py",
        "services/agents/app/hunt/lake_source.py": "/app/app/hunt/lake_source.py",
    },
    "ingest-worker": {
        "services/ingest/internal/normalizer/templates/syslog.yaml": "/app/templates/syslog.yaml",
        "services/ingest/internal/normalizer/templates/leef-syslog.yaml": "/app/templates/leef-syslog.yaml",
    },
    "fusion": {
        "services/fusion/app/services/promoter.py": "/app/app/services/promoter.py",
    },
}
SERVICES = ("api", "agents", "ingest-worker", "fusion", "web")


def run(*args, capture=False, cwd=None):
    return subprocess.run(
        args, check=True, text=True, cwd=cwd, stdout=subprocess.PIPE if capture else None
    ).stdout


def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def prepare_source(stage):
    source = stage / "source"
    run("git", "-C", ROOT, "worktree", "add", "--detach", source, BASE)
    patches = sorted((ROOT / "windows-release" / "patches").glob("*.patch"))
    if not patches:
        raise RuntimeError("No AiSOC patches found")
    for patch in patches:
        run("git", "-C", source, "apply", "--check", patch)
        run("git", "-C", source, "apply", patch)
        print(f"Applied {patch.name}", flush=True)
    return source


def check_bundle(archive):
    sidecar = archive.with_suffix(archive.suffix + ".sha256")
    expected = sidecar.read_text(encoding="utf-8-sig").split()[0].lower()
    if not re.fullmatch(r"[a-f0-9]{64}", expected) or digest(archive) != expected:
        raise RuntimeError("Base package SHA-256 mismatch")


def get_default_bundle(cache):
    cache.mkdir(parents=True, exist_ok=True)
    manifest = json.loads((ROOT / "windows-release" / "inputs.json").read_text(encoding="utf-8"))
    archive = cache / f"{PACKAGE}.tar"
    expected = manifest["archive_sha256"]
    if archive.is_file() and digest(archive) == expected:
        return archive
    with tempfile.TemporaryDirectory(prefix="download-", dir=cache) as temporary:
        pending = Path(temporary) / archive.name
        with pending.open("wb") as output:
            for name, size, sha256 in manifest["parts"]:
                print(f"Downloading {name}", flush=True)
                count = 0
                part = hashlib.sha256()
                with urlopen(f'{manifest["release"]}/{name}', timeout=60) as incoming:
                    while chunk := incoming.read(1024 * 1024):
                        count += len(chunk)
                        if count > size:
                            raise RuntimeError(f"Unexpected file size: {name}")
                        part.update(chunk)
                        output.write(chunk)
                if count != size or part.hexdigest() != sha256:
                    raise RuntimeError(f"Release part failed SHA-256 verification: {name}")
        if digest(pending) != expected:
            raise RuntimeError("Reassembled release input SHA-256 mismatch")
        pending.replace(archive)
    return archive


def package_time_replay(package, stage):
    output = stage / "timereplay-build"
    replay = package / "TimeReplay"
    scenario = replay / "scenario"
    run("docker", "build", "--platform", "linux/amd64", "--output",
        f"type=local,dest={output}", ROOT / "TimeReplay")
    run(output / "TimeReplay.test.exe", cwd=scenario)
    executable = replay / "TimeReplay.exe"
    shutil.copyfile(output / executable.name, executable)
    catalog = stage / "timereplay-catalog.json"
    run(executable, "--inspect", scenario / "scenario.json", catalog)
    result = json.loads(catalog.read_text(encoding="utf-8"))
    if not result["ids"] or len(result["ids"]) != len(set(result["ids"])):
        raise RuntimeError("Bundled Time Replay scenario is empty or contains duplicate IDs")
    print(f"Time Replay parsed {len(result['ids'])} distinct events", flush=True)


def image_id(tag):
    return run("docker", "image", "inspect", "--format", "{{.Id}}", tag, capture=True).strip()


def build_service(service, source, stage, old, new):
    if service == "web":
        run("docker", "build", "-f", source / "apps/web/Dockerfile", "-t", new, source)
        return
    context = stage / service
    context.mkdir()
    lines = [f"FROM {old}"]
    for relative, target in MODULES[service].items():
        local = source / relative
        shutil.copyfile(local, context / local.name)
        lines.append("COPY " + json.dumps([local.name, target]))
    if service == "api":
        lines.append("RUN AISOC_REPO_ROOT=/work python /work/scripts/ensure_env.py "
                     "--env /tmp/build-check.env && rm /tmp/build-check.env")
    python_files = [target for target in MODULES[service].values() if target.endswith(".py")]
    if python_files:
        lines.append("RUN python -m py_compile " + " ".join(python_files))
    (context / "Dockerfile").write_text("\n".join(lines) + "\n", encoding="ascii")
    run("docker", "build", "-t", new, context)
    for relative, target in MODULES[service].items():
        result = run("docker", "run", "--rm", "--network", "none", "--entrypoint",
                     "sha256sum", new, target, capture=True)
        if result.split()[0] != digest(source / relative):
            raise RuntimeError(f"Packaged source differs: {relative}")


def assemble(archive, source, stage, output):
    destination = output / f"{PACKAGE}.tar"
    if destination.exists():
        raise FileExistsError(destination)
    if run("docker", "info", "--format", "{{.OSType}}", capture=True).strip() != "linux":
        raise RuntimeError("Docker must be running Linux containers")
    with tarfile.open(archive, "r:") as bundle:
        bundle.extractall(stage, filter="data")
    package = stage / PACKAGE
    shutil.copytree(ROOT / "windows-release" / "package", package, dirs_exist_ok=True)
    package_time_replay(package, stage)
    bin_dir = package / "bin"
    if (bin_dir / "AiSOC" / ".env").exists():
        raise RuntimeError("Base contains an installed .env")
    image_tar = bin_dir / "aisoc-images.tar"
    image_checksum = bin_dir / "aisoc-images.sha256"
    if digest(image_tar) != image_checksum.read_text(encoding="utf-8-sig").split()[0].lower():
        raise RuntimeError("Bundled image archive checksum mismatch")
    inventory_path = bin_dir / "image-inventory.json"
    inventory = json.loads(inventory_path.read_text(encoding="utf-8-sig"))
    run("docker", "image", "load", "-i", image_tar)
    for entry in inventory:
        if image_id(entry["image"]) != entry["id"]:
            raise RuntimeError(f"Base image ID mismatch: {entry['image']}")
    compose = bin_dir / "AiSOC/infra/compose/docker-compose.detection-content.yml"
    startup = bin_dir / "Start-Windows.ps1"
    files = {path: path.read_bytes() for path in (compose, startup)}
    for service in SERVICES:
        entries = [row for row in inventory if row["image"].startswith(f"aisoc-local/{service}:")]
        if len(entries) != 1:
            raise RuntimeError(f"Expected a single deployment image for {service}")
        entry = entries[0]
        old = entry["image"]
        if old.encode() not in files[compose]:
            raise RuntimeError(f"Compose is missing {old}")
        new = f"aisoc-local/{service}:v22.2.0-release-{stage.name.split('-')[-1]}"
        build_service(service, source, stage, old, new)
        entry.update(image=new, id=image_id(new))
        for path, content in files.items():
            files[path] = content.replace(old.encode(), new.encode())
    for path, content in files.items():
        path.write_bytes(content)
    run("docker", "image", "save", "-o", image_tar, *(entry["image"] for entry in inventory))
    image_checksum.write_text(digest(image_tar) + "\n", encoding="ascii")
    inventory_path.write_text(json.dumps(inventory, indent=2) + "\n", encoding="ascii")
    env_file = bin_dir / "AiSOC" / ".env"
    try:
        start = package / "Start.ps1"
        validate = ("powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass",
                    "-File", start, "-ValidateOnly")
        run(*validate)
        first = digest(env_file)
        run(*validate)
        if digest(env_file) != first:
            raise RuntimeError("Repeat startup changed .env")
    finally:
        env_file.unlink(missing_ok=True)
    partial = stage / "release.partial"
    run("tar.exe", "-cf", partial, "-C", stage, PACKAGE)
    with tarfile.open(partial, "r:") as bundle:
        inventory_member = bundle.extractfile(f"{PACKAGE}/bin/image-inventory.json")
        if json.load(inventory_member) != inventory:
            raise RuntimeError("Final TAR inventory differs")
        if f"{PACKAGE}/bin/AiSOC/.env" in bundle.getnames():
            raise RuntimeError("Final TAR contains a generated .env")
    checksum = digest(partial)
    partial.replace(destination)
    destination.with_suffix(".tar.sha256").write_text(checksum + "\n", encoding="ascii")
    print(destination)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--base-package", type=Path)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--check-only", action="store_true")
    options = parser.parse_args()
    output = options.output.resolve()
    output.mkdir(parents=True, exist_ok=True)
    archive = options.base_package
    if archive:
        check_bundle(archive)
    elif not options.check_only:
        archive = get_default_bundle(output / "inputs")
    stage = Path(tempfile.mkdtemp(prefix="aisoc-stage-", dir=output))
    source = prepare_source(stage)
    if options.check_only:
        print(f"Applicable patches verified against {BASE}: {source}")
    else:
        assemble(archive.resolve(), source, stage, output)


if __name__ == "__main__":
    main()
