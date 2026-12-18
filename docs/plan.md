# Implementation plan

Build incrementally in this order. Do not jump ahead until the current phase is working.

## PHASE 1: Foundation
- Create the repository structure
- Configure Go
- Configure Next.js
- Configure PostgreSQL
- Create Docker Compose
- Add database migrations
- Add health checks

## PHASE 2: Payment core
- Implement banks and accounts
- Implement payment creation
- Implement payment validation
- Implement idempotency
- Implement payment state transitions
- Add backend tests

## PHASE 3: Financial engine
- Implement double-entry ledger
- Implement clearing
- Implement netting
- Implement liquidity-aware settlement
- Implement settlement queue
- Test financial invariants and concurrent operations

## PHASE 4: Event-driven processing (do last if disk space or time is limited)
- Add Kafka
- Publish payment lifecycle events
- Implement consumers
- Add retries and idempotency
- Test duplicate delivery and failure recovery

## PHASE 5: Graph analysis
- Build the Python analysis service
- Integrate NetworkX
- Construct payment dependency graphs
- Implement potential downstream exposure analysis
- Visualize the network

## PHASE 6: Scenario simulation (done: see phase6-summary.md)
- Create snapshots
- Implement disruption types
- Run baseline and disrupted simulations
- Save results

## PHASE 7: Recovery optimization
- Implement FIFO
- Implement priority queue
- Implement feasible-first
- Implement OR-Tools CP-SAT
- Compare all strategies using identical scenarios

## PHASE 8: Frontend
- Dashboard
- Bank and payment pages
- Clearing and settlement pages
- Network visualization
- Scenario simulator
- Recovery comparison
- Reconciliation and audit pages

## PHASE 9: Integration and quality
- Integrate all services
- Add automated tests
- Add seed data
- Add error handling
- Add logs
- Add Docker-based startup
- Write documentation
- Verify the entire demo flow

## Suggested build order for a working demo early
Phases 1, 2, 3, then 5, 6, 7, then 8, then 9. Do Phase 4 (Kafka, Redis) last.
