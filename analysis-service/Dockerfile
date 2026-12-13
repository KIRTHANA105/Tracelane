# ClearSet analysis service (SIMULATED data only).
# Stages: base (runtime deps) -> test (adds pytest; runs the suite) -> runtime (default).
#   tests:  docker build --target test -t clearset-analysis:test analysis-service && docker run --rm clearset-analysis:test
FROM python:3.12-slim AS base
ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    PIP_NO_CACHE_DIR=1 \
    PIP_DISABLE_PIP_VERSION_CHECK=1
WORKDIR /srv
COPY requirements.txt .
RUN pip install --root-user-action=ignore -r requirements.txt
COPY app ./app
COPY graph ./graph
COPY simulation ./simulation

FROM base AS test
COPY requirements-dev.txt .
RUN pip install --root-user-action=ignore -r requirements-dev.txt
COPY pytest.ini .
COPY tests ./tests
CMD ["python", "-m", "pytest", "-q"]

FROM base AS runtime
RUN useradd --system --uid 10001 --no-create-home analysis
USER analysis
EXPOSE 8000
# One worker: the graph work is CPU-bound and runs in FastAPI's threadpool.
CMD ["uvicorn", "app.main:app", "--host", "0.0.0.0", "--port", "8000", "--workers", "1", "--no-server-header"]
