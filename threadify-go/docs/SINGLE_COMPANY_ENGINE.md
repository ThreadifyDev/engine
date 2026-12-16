# One company per Engine

An Engine installation and its PostgreSQL database serve one company. The
Registry binding fixes the company identity, and the `companies` table rejects
a second row. Use a separate Engine and database for another company.

The database stores `company_id` on records so requests and archived events can
be verified against the bound company. Its indexes use the fields needed for
lookups and ordering without repeating that constant company ID. Uniqueness for
rulebooks, profiles, billing cycles, and managed identities is also
installation-wide.

Schema initialization enforces these installation-wide indexes and unique
constraints and verifies that the database contains at most one company. A
database containing multiple companies fails startup without deleting or merging
records; each company requires its own Engine installation and database.
