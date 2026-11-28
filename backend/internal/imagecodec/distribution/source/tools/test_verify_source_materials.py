import copy
import hashlib
import json
from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory
import unittest
from zipfile import ZipFile


TOOLS = Path(__file__).resolve().parent


def run(script, **paths):
    command = [sys.executable, str(TOOLS / script)]
    for name, path in paths.items():
        command.extend((f'--{name}', str(path)))
    return subprocess.run(command, capture_output=True, text=True)


def write_json(path, value):
    path.write_text(json.dumps(value))


class SourceMaterialsTest(unittest.TestCase):
    def test_collector_receipt_requires_a_notice_for_each_locked_archive(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            archives = root / 'archives'
            notices = root / 'notices'
            archives.mkdir()
            rows = []
            for name in ('first', 'second'):
                archive = archives / f'{name}.zip'
                with ZipFile(archive, 'w') as bundle:
                    bundle.writestr(f'{name}/COPYING', f'copyright {name}')
                rows.append({
                    'component': name, 'file': archive.name, 'kind': 'source',
                    'url': f'https://example.test/{archive.name}',
                    'sha256': hashlib.sha256(archive.read_bytes()).hexdigest(),
                })
            manifest = root / 'plan.json'
            lock = root / 'lock.json'
            write_json(manifest, {'sources': rows})
            write_json(lock, {'files': rows})

            result = run('collect_notices.py', lock=lock, archives=archives, output=notices)
            self.assertEqual(result.returncode, 0, result.stderr)
            receipt_path = notices / 'notices-manifest.json'
            receipt = json.loads(receipt_path.read_text())

            def verify(value):
                write_json(receipt_path, value)
                return run('verify_source_materials.py', manifest=manifest, lock=lock,
                           archives=archives, notices=notices)

            self.assertEqual(verify(receipt).returncode, 0)
            for field, replacement, diagnostic in (
                ('sourceArchive', rows[1]['file'], 'copyright coverage missing'),
                ('sourceSHA256', rows[1]['sha256'], 'copyright coverage missing'),
                ('sha256', '0' * 64, 'hash mismatch'),
            ):
                with self.subTest(field=field):
                    changed = copy.deepcopy(receipt)
                    changed['files'][0][field] = replacement
                    result = verify(changed)
                    self.assertEqual(result.returncode, 1, result.stderr)
                    self.assertIn(diagnostic, result.stdout)
            result = verify(dict(receipt, files=receipt['files'][1:]))
            self.assertEqual(result.returncode, 1, result.stderr)
            self.assertIn('copyright coverage missing: first.zip', result.stdout)

            write_json(lock, {'files': [dict(rows[0], sha256='0' * 64), rows[1]]})
            result = verify(receipt)
            self.assertEqual(result.returncode, 1, result.stderr)
            self.assertIn('lock does not match the source plan checksum', result.stdout)


if __name__ == '__main__':
    unittest.main()
