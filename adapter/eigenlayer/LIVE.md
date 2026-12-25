# Live EigenLayer reader

`live.go` reads mainnet through plain `eth_call` and `eth_getLogs`, all pinned to
one block. `valuation.go` turns strategy shares into ETH.

## Contracts

Addresses are from the mainnet table in the
[eigenlayer-contracts README](https://github.com/Layr-Labs/eigenlayer-contracts#deployments),
checked 2026-12-25 (DelegationManager reported version 1.13.1).

| Contract | Address | Used for |
|---|---|---|
| DelegationManager | `0x39053D51B77DC0d36036Fc1fCc8Cb819df8Ef37A` | `getDepositedShares`, `getWithdrawableShares`, `delegatedTo` |
| AllocationManager | `0x948a420b8CC1d6BFd0B6087C2E7c344a2CD0bc39` | `getRegisteredSets`: operator → AVS via operator sets |
| AVSDirectory | `0x135DDa560e946695d6f155dACaFC6f1F25C1F5AF` | legacy operator → AVS registrations, from logs only |

## Units

Strategy shares are not a common unit. At block 26705514 one stETH strategy share
was 1.11 stETH, and one sfrxETH is worth 1.18 ETH. Each position goes
shares → underlying token (`sharesToUnderlyingView`) → ETH:

| Token | ETH rate |
|---|---|
| native ETH, stETH, OETH | 1:1 (native or rebasing) |
| sfrxETH | `convertToAssets`, taking frxETH as 1 ETH |
| ETHx | Stader StakePoolsManager `getExchangeRate` |

These are protocol rates, not market prices. A token without a rate fails the
scan by design: add it to `ethRates` in `valuation.go`.

`restaked`, delegation amounts and operator totals are ETH wei. Each collateral
entry has `amount` in the token's own units and `eth_value` in ETH wei.

## Stakers per LRT

`configs/lrts.json` lists the contracts that hold each LRT's position. They change
when a protocol adds or retires one; each `_note` says which on-chain registry to
re-enumerate them from.

## Endpoints

State reads and the log scan can use different endpoints, because free ones rarely
do both. This pair worked on 2026-12-25:

```bash
RPC_URL=https://ethereum-rpc.publicnode.com \
XRAY_LOGS_RPC=https://rpc.mevblocker.io \
XRAY_AVS_FROM_BLOCK=19000000 ./scripts/snapshot.sh
```

Without `XRAY_AVS_FROM_BLOCK` only the last 250,000 blocks (about 5 weeks) of
AVSDirectory logs are read, so older registrations are missing. The full range is
about 850 requests and took 25 minutes on the free endpoint.

`xray check <dataset.json>` fails on a dataset with no backing, no operator → AVS
edges or a broken invariant. `scripts/snapshot.sh` runs it before replacing
`data/latest.json`, so CI goes red instead of publishing an empty graph.

Integration test:
`RPC_URL=<rpc> XRAY_LOGS_RPC=<rpc> go test ./adapter/eigenlayer/ -run TestLiveLRT -v`
