"""Validate authoring files with the pinned Harnest SDK before embedding them."""

from dataclasses import asdict
import gzip
import json
from pathlib import Path

from harnest.skills import FilesystemSkillSource, SkillDocument, SkillResource


ROOT = Path(__file__).resolve().parents[1]
SOURCE = ROOT / "guidance"
SKILLS_SOURCE = ROOT.parent / "threadify-go/skills"


def pack():
    instructions = SOURCE / "instructions.md"
    if instructions.is_symlink() or not instructions.read_text(encoding="utf-8").strip():
        raise ValueError("Missing Threadify instructions")
    root = SKILLS_SOURCE
    directories = sorted(p for p in root.iterdir() if p.is_dir() and not p.name.startswith((".", "_")))
    source = FilesystemSkillSource(directories)
    if not source.descriptors:
        raise ValueError("Empty Threadify skill catalog")
    skills = {}
    for descriptor in source.descriptors:
        directory = root / descriptor.id
        body = (directory / "SKILL.md").read_text(encoding="utf-8")
        document = SkillDocument(descriptor, body)
        references = {}
        refs_dir = directory / "references"
        if refs_dir.is_dir():
            for path in sorted(p for p in refs_dir.rglob("*") if p.is_file() and not p.name.startswith(".")):
                name = path.relative_to(directory).as_posix()
                resource = SkillResource(descriptor.id, descriptor.version, name, path.read_text(encoding="utf-8"))
                references[name] = resource.content
        skills[descriptor.id] = {"descriptor": asdict(descriptor), "body": document.instructions,
                                 "references": references}
    data = {"instructions": instructions.read_text(encoding="utf-8").strip(), "skills": skills}
    packed = gzip.compress(json.dumps(data, sort_keys=True, ensure_ascii=False).encode(), mtime=0)
    (ROOT / "native/guidance.json.gz").write_bytes(packed)


if __name__ == "__main__":
    pack()
