import os
from importlib.metadata import version as installed_version
from pathlib import Path

from packaging.version import Version

version = installed_version("stormedo")
parsed = Version(version)
if str(parsed) != version or parsed.epoch or parsed.local or len(parsed.release) != 3:
    raise ValueError("Use a normalized public version with three release components")
if os.environ["GITHUB_REF_NAME"] != f"sdk-python-v{version}":
    raise ValueError("Release tag must match the package version")
with Path(os.environ["GITHUB_OUTPUT"]).open("a") as output:
    output.write(f"version={version}\n")
