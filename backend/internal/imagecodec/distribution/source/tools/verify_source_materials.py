#!/usr/bin/env python3
"""Verify complete requested material coverage/hashes, not legal sufficiency."""
import argparse
import json
from pathlib import Path

from collect_notices import hash_file


def verify(path, want):
    if hash_file(path) != want:
        raise ValueError(f'hash mismatch: {path}')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ('manifest', 'lock', 'archives', 'notices'):
        parser.add_argument(f'--{name}', type=Path, required=True)
    parser.add_argument('--include-proxy-libintl', action='store_true')
    args = parser.parse_args()

    expected = [
        row for row in json.loads(args.manifest.read_text())['sources']
        if row['component'] != 'proxy-libintl' or args.include_proxy_libintl
    ]
    locked = {row['url']: row for row in json.loads(args.lock.read_text())['files']}
    notices = json.loads((args.notices / 'notices-manifest.json').read_text())
    covered = set()
    failures = []
    for row in notices['files']:
        try:
            verify(args.notices / row['file'], row['sha256'])
            covered.add((row['component'], row['sourceArchive'], row['sourceSHA256']))
        except (OSError, ValueError, KeyError) as error:
            failures.append({'notice': row.get('file'), 'error': str(error)})

    for entry in expected:
        try:
            row = locked[entry['url']]
            checksum = entry.get('sha256') or row['sha256']
            if checksum != row['sha256']:
                raise ValueError('lock does not match the source plan checksum')
            verify(args.archives / row['file'], checksum)
            if entry['kind'] == 'source' and (entry['component'], row['file'], checksum) not in covered:
                raise ValueError(f'copyright coverage missing: {row["file"]}')
        except (OSError, ValueError, KeyError) as error:
            failures.append({'url': entry['url'], 'error': str(error)})

    print(json.dumps({
        'status': 'incomplete' if failures else
                  'integrity-and-file-coverage-complete; legal/source-correspondence review still required',
        'requestedInputs': len(expected),
        'failures': failures,
    }, indent=2))
    return bool(failures)


if __name__ == '__main__':
    raise SystemExit(main())
