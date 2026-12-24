#!/usr/bin/env python3
"""Install published release binaries in Homebrew without rebuilding them."""

import argparse
import hashlib
import re
from pathlib import Path

from release_artifacts import TARGETS, archive_name, validate_metadata, verify_bundle

TAG = re.compile(r"v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\Z")
BINARY_URL = re.compile(r'^      url "https://github\.com/darron/prw/releases/download/(v[^"/]+)/(prw_[^"/]+\.tar\.gz)"\n      sha256 "([a-f0-9]{64})"$', re.MULTILINE)

def version(tag):
    match = TAG.fullmatch(tag)
    if not match:
        raise ValueError("release must be a stable vMAJOR.MINOR.PATCH tag")
    return tuple(int(part) for part in match.groups())


SERVICE = [
    '  service do',
    '    run [opt_bin/"prw", "daemon", "run", "--service", "homebrew"]',
    '    keep_alive true',
    '  end', '',
]


def render(tag, checksums, revision, *, service=True):
    lines = [
        'class Prw < Formula',
        '  desc "Watch GitHub pull requests for blockers, merges and releases"',
        '  homepage "https://github.com/darron/prw"',
        '  license "MIT"',
    ]
    for os_name, stanza in [('darwin', 'on_macos'), ('linux', 'on_linux')]:
        lines += ['', f'  {stanza} do']
        for arch, condition in [('arm64', 'on_arm'), ('amd64', 'on_intel')]:
            filename = archive_name(tag, os_name, arch)
            lines += [f'    {condition} do',
                      f'      url "https://github.com/darron/prw/releases/download/{tag}/{filename}"',
                      f'      sha256 "{checksums[filename]}"', '    end']
            if arch == 'arm64':
                lines.append('')
        lines.append('  end')
    lines += [
        '', '  # Preserve the exact executable published on GitHub.',
        '  skip_clean "bin/prw"', '', '  def install',
        '    bin.install "prw"', '  end', '',
        *(SERVICE if service else []), '  test do',
        '    assert_match "Usage: prw", shell_output("#{bin}/prw help")',
        f'    assert_equal "prw #{{version}} sha={revision} clean\\n", shell_output("#{{bin}}/prw version")',
        '    output = shell_output("#{bin}/prw config show --repo owner/repo --pr 42 --auth none")',
        '    assert_match(/"pr": 42/, output)',
        '  end', 'end', '',
    ]
    return '\n'.join(lines)


def current_tag(text):
    matches = BINARY_URL.findall(text)
    tags = {tag for tag, _, _ in matches}
    if len(tags) != 1:
        raise ValueError("formula must have exactly one release version")
    tag = tags.pop()
    version(tag)
    expected = {archive_name(tag, os_name, arch) for os_name, arch in TARGETS}
    checksums = {filename: checksum for _, filename, checksum in matches}
    revisions = re.findall(r' sha=([a-f0-9]{40}(?:[a-f0-9]{24})?) clean', text)
    if (len(matches) != 4 or set(checksums) != expected
            or any(found_tag != tag for found_tag, _, _ in matches)
            or len(revisions) != 1
            or text not in (render(tag, checksums, revisions[0]),
                            render(tag, checksums, revisions[0], service=False))):
        raise ValueError("unrecognized binary formula; refusing to overwrite manual changes")
    return tag


def update(tap, tag, assets, revision):
    validate_metadata(tag, revision)
    assets = Path(assets)
    verify_bundle(assets, tag)
    checksums = {archive_name(tag, os_name, arch): hashlib.sha256(
        (assets / archive_name(tag, os_name, arch)).read_bytes()).hexdigest()
        for os_name, arch in TARGETS}
    path = Path(tap) / 'Formula' / 'prw.rb'
    if path.is_symlink() or (path.exists() and not path.is_file()):
        raise ValueError("prw formula must be a regular file")
    if not path.exists():
        with path.open("x", encoding="utf-8") as file:
            file.write(render(tag, checksums, revision))
        return True
    text = path.read_text(encoding='utf-8')
    previous_tag = current_tag(text)
    if version(tag) < version(previous_tag):
        raise ValueError("refusing to downgrade the stable formula")
    changed = render(tag, checksums, revision)
    if changed == text:
        return False
    if tag == previous_tag and text != render(tag, checksums, revision, service=False):
        raise ValueError("refusing changed metadata for the same release")
    path.write_text(changed, encoding='utf-8')
    return True


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--tap-dir', required=True)
    parser.add_argument('--tag', required=True)
    parser.add_argument('--assets-dir', type=Path, required=True)
    parser.add_argument('--revision', required=True, help="verified release tag's Git commit SHA")
    args = parser.parse_args()
    try:
        changed = update(args.tap_dir, args.tag, args.assets_dir, args.revision)
    except (ValueError, OSError) as exc:
        parser.exit(1, f'Homebrew update refused: {exc}\n')
    print('Updated prw formula.' if changed else 'prw formula is already current.')


if __name__ == '__main__':
    main()
