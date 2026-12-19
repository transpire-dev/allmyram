---
search:
  exclude: true
---

## 21. Driver ABI diff

**Result: not run.** NVIDIA's open-gpu-kernel-modules has no 620.51.03
tag (its 620 tags on 2026-11-23: 620.70.06, 620.70.10, 620.73.04), so the
version nvproxy's newest ABI describes has no public source to diff
against. Where gVisor's 620.51.03 entry came from wasn't checked.

