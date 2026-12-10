"""Check maintained specification links, use-case indexes and declarations."""

import re
from pathlib import Path

from structured_data import read_document


def main():
    root = Path(__file__).resolve().parents[2]
    failures = []
    database = root / 'aplec-db'
    files = [root / 'README.adoc', root / 'cli/README.adoc', root / 'worker/README.adoc']
    for directory in ('aplec-db/specs', 'cli/docs'):
        files.extend((root / directory).rglob('*.adoc'))
    for path in files:
        text = path.read_text(encoding='utf-8')
        for target in re.findall(r'link:([^\s\[]+)\[', text):
            target = target.split('#', 1)[0].replace('{use_case_base}', '..' if path.parent.name == 'use_cases' else '.')
            if not target or '://' in target or '{' in target:
                continue
            if not (path.parent / target).exists():
                failures.append(f'{path.relative_to(root)}: {target}')
    declarations = [path for path in (database / 'specs').rglob('*')
                    if path.is_file() and path.name.endswith(('.aplec.yaml', '.aplec.yml', '.aplec.json'))]
    for declaration in sorted(declarations):
        spec = read_document(declaration)
        paths = [spec['entry_point'], *spec['constituents']]
        assert len(paths) == len(set(paths)), declaration
        for name in paths:
            assert (database / name).is_file(), name
        for requirement in spec['requirements']:
            assert requirement['path'] in paths, requirement
    system = database / 'specs'
    cases = sorted((system / 'use_cases').glob('AUC-*.adoc'))
    aggregate = (system / 'use_cases.adoc').read_text(encoding='utf-8')
    includes = re.findall(r'^include::use_cases/([^\[]+)\[leveloffset=\+1\]$', aggregate, re.M)
    assert includes == [path.name for path in cases], 'System aggregate differs from files'
    for path in cases:
        assert re.fullmatch(r'AUC-\d{3}-[a-z0-9]+(?:_[a-z0-9]+)*\.adoc', path.name), path
        text = path.read_text(encoding='utf-8')
        for field in ('Contract', 'Given', 'When', 'Then', 'Variants'):
            assert re.search(rf'^{field}:: .+', text, re.M), path
    if failures:
        raise SystemExit('\n'.join(failures))
    print(f'Validated {len(files)} maintained documents and {len(cases)} system use cases.')


if __name__ == '__main__':
    main()
