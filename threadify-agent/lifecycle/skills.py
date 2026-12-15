"""Expose the compiled catalog through Harnest's progressive skill API."""

import asyncio

from harnest import lifecycle
from harnest.lib.native import hook
from harnest.skills import (
    SkillDescriptor, SkillDocument, SkillNotFoundError, SkillPage, SkillResource,
    SkillSource, SkillValidationError, _rank_skill_descriptors,
)


class EmbeddedSkills(SkillSource):
    def __init__(self):
        self._items = tuple(SkillDescriptor(**entry) for entry in hook("skill_catalog"))
        self._by_id = {item.id: item for item in self._items}

    async def list(self, context, *, query=None, cursor=None, limit=50):
        if cursor is not None and not cursor.isdecimal():
            raise SkillValidationError("Invalid skill cursor")
        start = int(cursor or 0)
        # Match the pinned runtime's filesystem search, including typo ranking.
        items = _rank_skill_descriptors(self._items, query) if query else self._items
        end = start + limit
        return SkillPage(items[start:end], str(end) if end < len(items) else None)

    async def _read(self, op, skill_id, version, **kwargs):
        item = self._by_id.get(skill_id)
        if item is None:
            raise SkillNotFoundError("Skill unavailable")
        content = await asyncio.to_thread(hook, op, id=skill_id,
                                          version=item.version if version is None else version, **kwargs)
        if content is None:
            raise SkillNotFoundError("Skill version or resource unavailable")
        return item, content

    async def load(self, skill_id, context, *, version=None):
        item, content = await self._read("skill_document", skill_id, version)
        return SkillDocument(item, content)

    async def load_resource(self, skill_id, path, context, *, version=None):
        item, content = await self._read("skill_resource", skill_id, version, path=path)
        return SkillResource(item.id, item.version, path, content)


@lifecycle.skills.source("threadify")
def threadify_skills():
    return EmbeddedSkills()
