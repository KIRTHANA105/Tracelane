# How to run Tracelane

Tracelane is a **simulation**: no real banks, no real money. These steps run everything on your own machine.

## 1. What you need

- **Docker Desktop** (with Compose v2). Start it and wait until it says it is running.
- **Python 3** (only for the seed script; it uses the standard library, nothing to install).
- **Git**.

Go, Node.js and Postgres do **not** need to be installed: everything runs in containers.

Free ports: `3000` (website), `8080` (API) and `5433` (database).

## 2. Get the code

```bash
git clone https://github.com/KIRTHANA105/Tracelane.git
cd Tracelane
```

## 3. Create your settings file

```bash
cp .env.example .env
```

Open `.env` and change `POSTGRES_PASSWORD` to any password made of letters and digits only (no symbols).
Leave the other lines as they are. `.env` is never committed.

On the PowerShell terminal use `Copy-Item .env.example .env` instead of `cp`.

## 4. Start everything

```bash
docker compose up --build
```

The first build takes several minutes (it downloads images and installs the optimizer). Wait until the log shows
the backend serving and the frontend ready. Startup order is automatic:
database, then migrations, then backend, analysis service and website.

To run it in the background instead, add `-d`:

```bash
docker compose up --build -d
docker compose ps          # backend, analysis and postgres should say "healthy"
```

## 5. Load the demo data

In a second terminal, in the same folder:

```bash
python scripts/seed/seed.py
```

(On Windows, use `py scripts/seed/seed.py` if `python` is not found.)

It creates 5 simulated banks, 35 payments, one settled batch and two scenarios, each with the four recovery
strategies stored. It prints a comparison table for each scenario. It only works on an **empty** database; running
it again is safe and changes nothing.

## 6. Open it

| What | Where |
|---|---|
| The website | http://localhost:3000 |
| API health check | http://localhost:8080/api/v1/health |
| API readiness | http://localhost:8080/api/v1/ready |

Pages: Overview, Banks, Payments, Clearing, Settlement, Network, Scenarios, Reports, Status.

## 7. A quick tour (about 5 minutes)

1. **Overview**: banks, liquidity and recent payments.
2. **Settlement**: open `SEED-BATCH-1` to see its schedule and attempts.
3. **Scenarios**: under "Recent scenarios" click **Open** on "Seed: liquidity shock at EASTBK".
4. **Compare strategies** (same page): see FIFO, Priority, Feasible first and the CP-SAT optimizer side by side,
   the best one by objective, and any note saying the optimizer is *not* best.
5. **Reports**: download a CSV or use **Print / Save as PDF**.

## 8. Stop, restart, reset

```bash
docker compose down            # stop; your data is kept
docker compose up -d           # start again (add --build after code changes)
docker compose down -v         # stop AND DELETE all data (the database volume)
```

After `down -v`, run steps 4 and 5 again to get a fresh database with the demo data.

## 9. Run the checks (optional)

```bash
# Website: lint, types, unit tests, production build
cd frontend && npm install && npm run lint && npm run typecheck && npm test && npm run build

# Python analysis service (runs in Docker, nothing installed on your machine)
docker build --target test -t clearset-analysis:test analysis-service
docker run --rm clearset-analysis:test

# Go backend: needs Go 1.27+. Without TEST_DATABASE_URL the database tests are skipped.
cd backend && go vet ./... && go test ./...
```

Database tests are destructive and only run against a database whose name ends in `_test` (the stack creates
`clearset_test`):

```bash
export TEST_DATABASE_URL="postgres://clearset:<your-password>@localhost:5433/clearset_test?sslmode=disable"
cd backend && go test ./tests -run Migrations -count=1
```

## 10. If something goes wrong

| Problem | Fix |
|---|---|
| `POSTGRES_PASSWORD` is required / not set | You skipped step 3. Create `.env` and set the password. |
| Port already in use (3000, 8080 or 5433) | Stop the other program, or change the host port in `docker-compose.yml`. |
| The seed says "cannot reach" the API | The stack is not up yet. Check `docker compose ps` and wait for `backend` to be healthy. |
| The seed says the database already holds other banks | It needs an empty database. Reset with `docker compose down -v`, then step 4. |
| Website shows "backend could not be reached" | The backend is down or still starting. `docker compose logs backend`. |
| Graph or optimizer pages say the analysis service is unavailable | `docker compose logs analysis`; it restarts with `docker compose up -d analysis`. |
| The optimizer answers "too many payments" | It takes at most 40 payments that can settle. Seed data stays under that. |
| Disk full during build | `docker system prune` removes unused images and cache (it asks first). |
