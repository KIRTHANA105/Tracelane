"""ClearSet analysis service (SIMULATED data only).

Stateless: every request carries a full snapshot; nothing is stored and the
service has no database access. Called only by the Go backend over the
internal Docker network (its port is not published).
"""

from __future__ import annotations

import json
import logging

from fastapi import FastAPI, Request
from fastapi.exceptions import RequestValidationError
from fastapi.responses import Response
from starlette.exceptions import HTTPException as StarletteHTTPException

from app.schemas import (INT64_MAX, AffectedRequest, ExposureRequest, NetworkRequest, SimulateRequest, Snapshot,
                         ValidateRequest, check_snapshot)
from graph import analyses
from recovery import compare
from recovery.config import RecoverRequest
from simulation import report

log = logging.getLogger("clearset.analysis")

MAX_BODY_BYTES = 32 * 1024 * 1024

app = FastAPI(title="ClearSet analysis service (simulated)", docs_url=None, redoc_url=None, openapi_url=None)


class AmountOverflow(Exception):
    pass


def _check_values(v, path: str = "$") -> None:
    """Money stays integer: refuse floats, and ints outside int64 (the Go side decodes int64)."""
    if isinstance(v, bool) or v is None or isinstance(v, str):
        return
    if isinstance(v, float):
        raise TypeError(f"float in response at {path}")
    if isinstance(v, int):
        if not -INT64_MAX - 1 <= v <= INT64_MAX:
            raise AmountOverflow(path)
        return
    if isinstance(v, dict):
        for k, x in v.items():
            _check_values(x, f"{path}.{k}")
        return
    if isinstance(v, list):
        for i, x in enumerate(v):
            _check_values(x, f"{path}[{i}]")
        return
    raise TypeError(f"unexpected {type(v).__name__} in response at {path}")


def encode(body: dict) -> bytes:
    """Deterministic JSON: fixed key order (as built), no spaces, no floats."""
    _check_values(body)
    return json.dumps(body, ensure_ascii=False, separators=(",", ":"), allow_nan=False).encode()


def json_response(body: dict, status: int = 200) -> Response:
    return Response(content=encode(body), status_code=status, media_type="application/json")


def error(status: int, code: str, message: str, fields: list | None = None, details: dict | None = None) -> Response:
    e: dict = {"code": code, "message": message}
    if fields:
        e["fields"] = [{"field": f, "message": m} for f, m in fields]
    if details:
        e["details"] = details
    return json_response({"error": e}, status)


@app.middleware("http")
async def limit_body(request: Request, call_next):
    n = request.headers.get("content-length")
    if n is not None and n.isdigit() and int(n) > MAX_BODY_BYTES:
        return error(413, "request_too_large", f"body over {MAX_BODY_BYTES} bytes")
    return await call_next(request)


@app.exception_handler(RequestValidationError)
async def on_validation_error(_: Request, exc: RequestValidationError) -> Response:
    fields = []
    for e in exc.errors():
        loc = [str(p) for p in e.get("loc", ()) if p != "body"]
        field = ""
        for p in loc:
            field += f"[{p}]" if p.isdigit() else (f".{p}" if field else p)
        fields.append((field or "body", e.get("msg", "invalid")))
    return error(422, "validation_failed", "request validation failed", fields)


@app.exception_handler(StarletteHTTPException)
async def on_http_error(_: Request, exc: StarletteHTTPException) -> Response:
    code = {404: "not_found", 405: "method_not_allowed"}.get(exc.status_code, "http_error")
    return error(exc.status_code, code, str(exc.detail))


@app.exception_handler(Exception)
async def on_unexpected(_: Request, exc: Exception) -> Response:
    log.exception("unexpected error")
    return error(500, "internal_error", "unexpected error; details only in server logs")


def run(snapshot: Snapshot, fn) -> Response:
    if errs := check_snapshot(snapshot):
        return error(422, "validation_failed", "snapshot is inconsistent", errs)
    try:
        return json_response(fn())
    except analyses.AnalysisError as e:
        return error(422, e.code, e.message, details=e.details)
    except AmountOverflow as e:
        return error(422, "amount_overflow", "a total does not fit in a 64-bit integer", details={"path": str(e)})


@app.get("/health")
def health() -> Response:
    return json_response({"status": "ok", "service": "clearset-analysis", "simulated": True})


# Plain `def` endpoints: FastAPI runs them in its threadpool, so CPU-bound
# graph work never blocks the event loop.
@app.post("/v1/network")
def network(req: NetworkRequest) -> Response:
    return run(req.snapshot, lambda: analyses.network(req.snapshot))


@app.post("/v1/affected-payments")
def affected(req: AffectedRequest) -> Response:
    return run(req.snapshot, lambda: analyses.affected_payments(req.snapshot, req.payment_id, req.max_depth))


@app.post("/v1/bank-exposure")
def exposure(req: ExposureRequest) -> Response:
    return run(req.snapshot, lambda: analyses.bank_exposure(req.snapshot, req.bank_id))


@app.post("/v1/simulate")
def simulate(req: SimulateRequest) -> Response:
    return run(req.snapshot, lambda: report.analyze(req))


@app.post("/v1/validate")
def validate(req: ValidateRequest) -> Response:
    return run(req.snapshot, lambda: report.validate(req))


@app.post("/v1/recover")
def recover(req: RecoverRequest) -> Response:
    """All four recovery strategies on one problem. `result` is deterministic (hash it); `timing`
    holds wall-clock milliseconds and is not."""
    def go() -> dict:
        result, timing = compare.recover(req)
        return {"result": result, "timing": timing}
    return run(req.snapshot, go)
