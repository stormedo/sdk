import email.parser
import hashlib
import json
import shutil
import subprocess
import sys
import tempfile
import zipfile
from pathlib import Path

root = Path(__file__).resolve().parents[1]
with tempfile.TemporaryDirectory(prefix="stormedo-python-package-") as temporary:
    workspace = Path(temporary)
    output = workspace / "dist"
    subprocess.run(["uv", "build", "--out-dir", str(output)], cwd=root, check=True)
    (wheel,) = output.glob("*.whl")
    (sdist,) = output.glob("*.tar.gz")
    with zipfile.ZipFile(wheel) as archive:
        names = archive.namelist()
        assert "stormedo/py.typed" in names
        assert any(name.endswith("/licenses/LICENSE") for name in names)
        (metadata_name,) = [
            name for name in names if name.endswith(".dist-info/METADATA")
        ]
        metadata = email.parser.Parser().parsestr(archive.read(metadata_name).decode())
        assert metadata["License-Expression"] == "MIT"
        assert metadata["Name"] == "stormedo"
    consumer = workspace / "python"
    shutil.copytree(
        root / "tests", consumer / "tests", ignore=shutil.ignore_patterns("__pycache__")
    )
    fixtures = workspace / "fixtures"
    fixtures.mkdir(parents=True)
    shutil.copy(
        root.parent / "fixtures/delivery-signature-fixtures.json", fixtures
    )
    environment = workspace / "venv"
    subprocess.run(
        ["uv", "venv", "--python", sys.executable, str(environment)], check=True
    )
    python = environment / "bin/python"
    exported = subprocess.check_output(
        [
            "uv",
            "export",
            "--locked",
            "--no-emit-project",
            "--no-hashes",
            "--format",
            "requirements-txt",
        ],
        cwd=root,
        text=True,
    )
    requirements = workspace / "requirements.txt"
    requirements.write_text(exported)
    subprocess.run(
        [
            "uv",
            "pip",
            "install",
            "--python",
            str(python),
            "-r",
            str(requirements),
            str(wheel),
        ],
        check=True,
    )
    subprocess.run(
        [str(python), "-m", "pytest", "-q", "tests"], cwd=consumer, check=True
    )
    subprocess.run(
        [
            str(python),
            "-c",
            "import stormedo; from stormedo import Stormedo, AsyncStormedo, DeliveryVerifier, AsyncDeliveryVerifier; print(stormedo.__file__)",
        ],
        cwd=consumer,
        check=True,
    )
    artifacts = root / "dist"
    if artifacts.exists():
        shutil.rmtree(artifacts)
    artifacts.mkdir(exist_ok=True)
    checksums = []
    for artifact in (wheel, sdist):
        shutil.copy(artifact, artifacts)
        checksums.append(
            f"{hashlib.sha256(artifact.read_bytes()).hexdigest()}  {artifact.name}\n"
        )
    (artifacts / "SHA256SUMS").write_text("".join(sorted(checksums)))
    print(
        json.dumps(
            {
                "verified_wheel": str(artifacts / wheel.name),
                "python": sys.version.split()[0],
            }
        )
    )
