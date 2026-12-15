"""One shared Harnest store for sessions and private checkpoints."""

import os
from harnest import lifecycle
from harnest.lib.native import HarnestHost

from harnest.store import MemoryStore, PostgresStore


_database_url = os.getenv("HARNEST_DATABASE_URL", "").strip()
store = PostgresStore(_database_url) if _database_url else MemoryStore()


@lifecycle.storage.sessions
@lifecycle.storage.durability
def session_store():
    """Share session and execution state in the configured store."""

    return store


@lifecycle.storage.custom("threadify")
def threadify():
    return HarnestHost()
