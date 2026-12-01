---
tags: [architecture, cache]
source: Lecture 19
---
# MESI protocol

MESI is the four-state invalidation protocol used by most snooping caches. It adds an Exclusive state to MSI so that a private read followed by a write needs no bus transaction.

## States

| State | Meaning | Dirty | Other copies |
|:--|:--|:-:|:-:|
| M (Modified) | only valid copy, changed | yes | none |
| E (Exclusive) | only copy, clean | no | none |
| S (Shared) | clean, maybe elsewhere | no | possible |
| I (Invalid) | not present | — | — |

^state-table

## Transitions

On a local write in state `S`, the cache broadcasts `BusUpgr` and moves to `M`. A snooped `BusRd` in `M` forces a write-back:

```c
switch (state) {
case M:
    if (snoop == BUS_RD) { write_back(line); state = S; }
    break;
case E:
    if (local == WRITE) state = M;   /* silent upgrade */
    break;
}
```

See [[キャッシュ一貫性#スヌープ方式]] for why snooping does not scale, and the original paper by Papamarcos and Patel (https://doi.org/10.1145/800015.808204).

## Open questions

- [ ] Does MOESI's Owned state help on our workload?
- [x] Check whether the L2 is inclusive
- [ ] Measure `BusUpgr` frequency with `perf c2c`
