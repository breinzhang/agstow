import re
import sys
from pathlib import Path


def main(tag: str, checksums_path: Path) -> None:
    if not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", tag):
        raise SystemExit(f"Expected a stable release tag, got {tag!r}")

    checksums = {}
    for line in checksums_path.read_text(encoding="utf-8").splitlines():
        if line.strip():
            digest, asset = line.split(maxsplit=1)
            checksums[asset] = digest

    version = tag[1:]
    repo = "https://github.com/breinzhang/agstow"
    print(f'''class Agstow < Formula
  desc "Link shared AI coding agent assets into project workspaces"
  homepage "{repo}"
  version "{version}"
  license "Apache-2.0"''')

    for platform, goos in (("macos", "darwin"), ("linux", "linux")):
        print(f"\n  on_{platform} do")
        for arch, goarch in (("arm", "arm64"), ("intel", "amd64")):
            asset = f"agstow_{version}_{goos}_{goarch}.tar.gz"
            digest = checksums.get(asset, "")
            if not re.fullmatch(r"[0-9a-f]{64}", digest):
                raise SystemExit(f"Missing or invalid SHA-256 for {asset}")
            print(f'''    on_{arch} do
      url "{repo}/releases/download/{tag}/{asset}"
      sha256 "{digest}"
    end''')
        print("  end")

    print('''
  def install
    bin.install "agstow"
  end

  test do
    assert_match "agstow v#{version}", shell_output("#{bin}/agstow version")
  end
end''')


if __name__ == "__main__":
    main(sys.argv[1], Path(sys.argv[2]))
