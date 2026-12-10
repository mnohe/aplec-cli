"""Authored YAML preserves values and refuses ambiguous or executable inputs."""

import json
import importlib.util
from pathlib import Path
import tempfile
import unittest

from structured_data import read_document, yaml_module, yaml_text

workspace = Path(__file__).resolve().parents[2]
worker_spec = importlib.util.spec_from_file_location('worker_document_input', workspace / 'worker/scripts/document_input.py')
worker_input = importlib.util.module_from_spec(worker_spec)
worker_spec.loader.exec_module(worker_input)
readers = (read_document, worker_input.read_document)


class StructuredDataTests(unittest.TestCase):
    def test_yaml_and_legacy_json_preserve_exact_values(self):
        value = {'owner_instructions': 'Original user scope: €25 total.\nKeep this exact text.\n',
                 'enabled': False, 'count': 9007199254740993, 'items': ['on', 'yes', 'null', '01']}
        with tempfile.TemporaryDirectory() as directory:
            for suffix, content in [('yaml', yaml_text(value)), ('json', json.dumps(value))]:
                path = Path(directory) / ('configuration.' + suffix)
                path.write_text(content, encoding='utf-8')
                for reader in readers:
                    self.assertEqual(reader(path), value)

    def test_invalid_yaml_is_refused(self):
        cases = ['key: one\nkey: two\n', 'x: &original 1\ny: *original\n',
                 'x: !unknown value\n', '---\nx: 1\n---\nx: 2\n',
                 '1: value\n', 'x: .nan\n', 'x: !!str value\n', 'x: !!binary SGk=\n',
                 'x: 2026-12-09\n', 'x: [unterminated\n']
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'configuration.yaml'
            for content in cases:
                with self.subTest(content=content):
                    path.write_text(content, encoding='utf-8')
                    for reader in readers:
                        with self.assertRaises((ValueError, yaml_module().YAMLError)):
                            reader(path)

    def test_yaml_core_boolean_names_remain_literal_strings(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'configuration.yaml'
            path.write_text('environment:\n  ON: off\n  yes: no\nenabled: true\ndisabled: FALSE\n', encoding='utf-8')
            for reader in readers:
                self.assertEqual(reader(path), {'environment': {'ON': 'off', 'yes': 'no'},
                                                'enabled': True, 'disabled': False})
            path.write_bytes('key: value\n'.encode('utf-16'))
            for reader in readers:
                with self.assertRaises(UnicodeError):
                    reader(path)

    def test_repository_inputs_are_canonical_yaml(self):
        specifications = workspace / 'aplec-db/specs'
        for name, identity in [('aplec_system.aplec.yaml', 'aplec:system'),
                               ('aplec_telemetry.aplec.yaml', 'aplec:telemetry'),
                               ('worker/aplec_worker.aplec.yaml', 'aplec:worker')]:
            path = specifications / name
            self.assertFalse(path.with_suffix('.json').exists())
            self.assertEqual(read_document(path)['id'], identity)
        plan = specifications / 'qualification_plan.yaml'
        self.assertFalse(plan.with_suffix('.json').exists())
        self.assertEqual(read_document(plan)['format'], 'aplec-qualification/1')

    def test_literal_and_folded_strings_keep_decoded_meaning(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'configuration.yaml'
            path.write_text('literal: |\n  Owner scope.\n  Retain this line.\nfolded: >\n  One continued\n  sentence.\n', encoding='utf-8')
            for reader in readers:
                self.assertEqual(reader(path), {'literal': 'Owner scope.\nRetain this line.\n',
                                                'folded': 'One continued sentence.\n'})

    def test_numeric_resolution_matches_the_native_yaml_json_projection(self):
        cases = {'08': 8, '0o77': 63, '077': 63, '0b11': 3, '0x10': 16,
                 '1_000': 1000, '1:20': '1:20', '1e3': 1000, '1.0e3': 1000,
                 '1e+3': 1000, '9007199254740993': 9007199254740993,
                 '18446744073709551616': 18446744073709551616}
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'configuration.yaml'
            for literal, expected in cases.items():
                with self.subTest(literal=literal):
                    path.write_text('value: ' + literal + '\n', encoding='utf-8')
                    for reader in readers:
                        self.assertEqual(reader(path), {'value': expected})

    def test_document_size_is_bounded(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'configuration.yaml'
            path.write_text('name: example\n', encoding='utf-8')
            with self.assertRaisesRegex(ValueError, 'exceeds'):
                read_document(path, max_bytes=4)


if __name__ == '__main__':
    unittest.main()
