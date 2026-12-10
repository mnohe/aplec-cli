"""Refresh authored declarations in Aplec's database-owned specifications.

This changes authored specs only; it neither commits intent nor creates or schedules tasks.
"""
import argparse
import re
import subprocess
from pathlib import Path

from structured_data import yaml_text


def requirements(store, directory, prefix):
    result = []
    for path in sorted(directory.glob(f'{prefix}-*.adoc')):
        text = path.read_text(encoding='utf-8')
        title = re.search(r'^= ([A-Z]+-\d{3}): (.+)$', text, re.M)
        variants = re.search(r'^Variants:: (.+)$', text, re.M)
        if not title or not variants:
            raise ValueError(f'Missing acceptance identity or variants: {path}')
        names = re.findall(r'`([a-z0-9_]+)`:', variants[1])
        if not names or len(names) != len(set(names)):
            raise ValueError(f'Invalid variants: {path}')
        result.append(dict(id=title[1], title=title[2], path=path.relative_to(store).as_posix(), variants=names))
    return result


def write(path, declaration):
    path.write_text(yaml_text(declaration), encoding='utf-8', newline='\n')


def main():
    root = Path(__file__).resolve().parents[2]
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--store', type=Path, default=root / 'aplec-db')
    parser.add_argument('--aplec', type=Path, help='Optionally validate all declarations using this installed CLI')
    args = parser.parse_args()
    store = args.store.resolve(strict=True)
    system = store / 'specs'
    acceptance = requirements(store, system / 'use_cases', 'AUC')
    telemetry = next(item for item in acceptance if item['id'] == 'AUC-023')
    write(system / 'aplec_telemetry.aplec.yaml', dict(id='aplec:telemetry', title='Optional Aplec telemetry',
        entry_point='specs/telemetry.adoc', constituents=[telemetry['path']], requirements=[telemetry]))
    excluded = {'specs/telemetry.adoc', telemetry['path'], 'specs/use_cases.adoc', 'specs/use_cases/README.adoc'}
    files = sorted(path.relative_to(store).as_posix() for path in system.glob('*.adoc'))
    files += sorted(path.relative_to(store).as_posix() for path in system.glob('*.schema.json'))
    files += sorted(path.relative_to(store).as_posix() for path in (system / 'use_cases').glob('*.adoc'))
    files = [name for name in files if name not in excluded]
    files += sorted(path.relative_to(store).as_posix() for path in (system / 'cli').glob('*.adoc'))
    write(system / 'aplec_system.aplec.yaml', dict(id='aplec:system', title='Aplec specification and execution coordination',
        entry_point='specs/README.adoc', constituents=[name for name in files if name != 'specs/README.adoc'],
        requirements=[item for item in acceptance if item['id'] != 'AUC-023'], governing=['aplec:telemetry']))
    worker = system / 'worker'
    files = sorted(path.relative_to(store).as_posix() for path in worker.rglob('*')
                   if path.is_file() and path.suffix in ('.adoc', '.json', '.yaml', '.yml') and '.aplec.' not in path.name)
    write(worker / 'aplec_worker.aplec.yaml', dict(id='aplec:worker', title='Aplec standalone worker',
        entry_point='specs/worker/architecture.adoc', constituents=[name for name in files if name != 'specs/worker/architecture.adoc'],
        requirements=requirements(store, worker / 'use_cases', 'WUC'), governing=['aplec:telemetry']))
    if args.aplec:
        subprocess.run([str(args.aplec.resolve()), 'spec', 'validate', '--store', str(store)], check=True)


if __name__ == '__main__':
    main()
