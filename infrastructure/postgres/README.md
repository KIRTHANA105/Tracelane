# infrastructure/postgres

PostgreSQL 16 (alpine) runs from the root `docker-compose.yml`.

- `init/01-create-test-db.sql` runs once when the data volume is first created.
  It creates `clearset_test`, used only by the backend integration tests.
  If your volume predates this file, run `docker compose down -v` to recreate it
  (this deletes all local simulated data), or create the database manually.
- Schema is **not** managed here. It lives in `backend/migrations/` and is
  applied by the `migrate` service (`server migrate up`).
- Host port is **5433** (not 5432) to avoid clashing with a locally installed
  PostgreSQL.
