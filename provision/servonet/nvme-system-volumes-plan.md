# NVMe system-volume migration + Ceph coexistence — servonet

**Status: planned, not executed. Destructive per node (wipe+reinstall). Needs explicit go-ahead.**
**Date: 2026-12-19 (facts below verified read-only against the live cluster)**

## Current layout (verified 2026-12-19)

| Component | Location | Notes |
|---|---|---|
| OS + EPHEMERAL `/var` | eMMC `/dev/mmcblk0` (~29 GB) | ETCD, CRI, KUBELET, LOG are directories under `/var` |
| Ceph OSD | **whole NVMe disk per node** | rook `CephCluster` (helmrelease `cluster/apps/rook-ceph/rook-ceph/cluster/helmrelease.yaml`) pins `/dev/disk/by-id/nvme-*` per node, `useAllDevices: false`, `osdsPerDevice: "1"`, bluestore. Micron 1TB on tom-7110/tom-c86c, TeamGroup 1TB on tom-44dd |
| Ceph mons | hostPath `/var/lib/rook/mon-{a,b,c}/data` → **eMMC** | mon-a=tom-7110 (56 restarts!), mon-b=tom-44dd, mon-c=tom-c86c. Store ~56 MB each |
| mgr / rgw | hostPath / stateless | mgr-a on tom-44dd; rgw 1 instance, data in Ceph pools |
| Pools | `ceph-blockpool` size=3 min_size=2 | 299 GiB raw used of 2.85 TiB (~10%); 3 OSDs up/in |
| volsync backups | kopia repo on **NAS** `nas.lan:/mnt/storage/apps/kopia` (NFS) | external to the cluster — restores are meaningful and safe during this work |
| Local PVs | none | zero PVs on `openebs-hostpath`; default SC is `ceph-block` (RBD) |

## Why

tom-7110's etcd WAL saw 4–14 s `fdatasync` stalls on the eMMC under containerd
image-pull + log churn → local apiserver reads timed out → controller-manager /
scheduler lost leader-election leases and crash-looped cluster-wide (2026-12-19
incident). Defrag that day: etcd DB 200 MB → 79–88 MB per member (snapshot
`~/etcd-backups/servonet-pre-defrag-20261219-0011.db`). Relief, not a cure —
the structural fix moves the churn off the eMMC.

## Target layout (per node)

- eMMC: OS + EPHEMERAL `/var` (drops to a few GB: mon data, rook logs, misc)
- NVMe (~954 GiB usable):
  - Talos system-volume partitions: ETCD 16 GiB, CRI 256 GiB, KUBELET 64 GiB,
    LOG 8 GiB (maxes sum 344 GiB) — carved by Talos at (re)provisioning time
  - ~610 GiB unallocated remainder → one Ceph OSD partition (created post-install,
    see Phase E)

Ceph total drops 2.85 TiB → ~1.8 TiB raw; against ~300 GiB used that's still ~6x headroom.

## Hard constraints (verified)

1. **Volume backing is fixed at first provisioning.** `apply-config --dry-run` on a
   running node rejects the new docs: `the backing of the "ETCD" system volume cannot
   be changed after creation`. Only a wipe+reinstall honors them. Side effect:
   `just servonet apply-config <node>` fails on every not-yet-migrated node until it
   is migrated — deliberate guardrail, don't strip the docs to work around it.
2. **Rook consumes whole disks or pre-existing partitions only** (ceph-volume does not
   create partitions). After Talos carves the NVMe, the whole-disk by-id path still
   resolves — **if the old rook device entry is still live when the node comes back,
   rook would OSD-on-whole-disk and clobber the Talos partitions.** The device entry
   must be removed from the helmrelease *before* the node rejoins (Phase B) and only
   re-added pointing at the carved partition (Phase E).
3. **One mon per node on eMMC hostPath** — each reinstall wipes one mon's store.
   Quorum survives (2/3); the wiped mon needs the recovery in Phase D.
4. `cluster.discovery.enabled: true` + stable hostnames → etcd membership auto-rejoins
   after `remove-member` + reinstall. Machine identity/kubelet certs regenerate;
   kubeconfig and cluster CA are unaffected.

---

## Phase 0 — volsync restore test ✅ DONE 2026-12-20 (both passed, byte-identical)

Ran two restore tests (freshrss + lldap) via throwaway ReplicationDestinations
cloned from the production RD specs under new names (`*-dst-restoretest`, cache
shrunk 10Gi/5Gi→2Gi since no node has >8GiB eMMC headroom for the openebs-hostpath
cache). Results:

- **freshrss**: 13/13 files md5-identical to live (dataset is mostly placeholder
  scaffolding — weak on its own, hence the second test).
- **lldap**: real data verified — `users.db` (442,368-byte sqlite) and
  `lldap_config.toml` md5-identical to live.
- Mechanism learned (matters for future restores): `trigger.manual: restore-once`
  runs mover #1 (kopia from NAS repo → **ephemeral** dest PVC) then mover #2
  (snapshots the dest PVC). The durable artifact is the **latestImage
  VolumeSnapshot** (ownerRef → RD; GC'd when the RD is deleted). The dest and
  cache PVCs are cleaned up automatically. Verify a restore by cloning a PVC from
  the artifact snapshot (`dataSource`) and md5-comparing against live.
- Restored files are owned by mover uid 3002 (expected; see skill
  `volsync-restore-ownership-fix`) — harmless for test PVCs, relevant for real ones.
- Cleanup verified: zero restoretest orphans (snapshots/PVCs/pods/jobs), original
  14 RS/RDs untouched, live apps Running.
- Side observation: openebs-localpv-provisioner logs recurring
  `etcdserver: request timed out` leader-election errors — consistent with the
  eMMC etcd issue; expect relief after the NVMe migration.

## Pre-migration checklist (done 2026-12-20 unless noted)

1. **tuppr disabled** (it holds pending `TalosUpgrade v1.14.8` + `KubernetesUpgrade
   v1.38.0` CRs and could fire upgrades mid-migration):
   ```sh
   kubectl patch kustomization tuppr tuppr-versions -n flux-system --type merge -p '{"spec":{"suspend":true}}'
   kubectl scale deploy tuppr -n kube-system --replicas=0
   ```
   Verified: 0 tuppr pods, both KS suspended. Its validating webhook only intercepts
   tuppr's own CRs (failurePolicy Fail) — inert while flux is suspended.
   **Re-enable after migration**: `kubectl scale deploy tuppr -n kube-system --replicas=2`
   + unsuspend both KS. Expect it to then target v1.14.8/v1.38.0 — run that as a
   separate, deliberate operation once the cluster is stable (Ceph HEALTH_OK gates it).
2. **Reflash image = schematic `00338ef3…` @ v1.14.5** (NOT the older 1.14.2 raw):
   - Runtime schematic on the nodes today is `aa932d94…` = the bootstrap-era schematic
     (sbc-rockchip + rockchip-rknn, NO nfsrahead). The repo schematic file gained
     `siderolabs/nfsrahead` in 4325c966 → renders `00338ef3…` (strict superset —
     the machineconfig's NFS EtcFileConfigs already assume it). Reflashing with
     `00338ef3` aligns runtime with repo intent and makes the stored install image
     match the runtime again, which permanently fixes tuppr's BuildTargetImage error.
   - Template bumped `machine.install.image` v1.14.2 → **v1.14.5** (matches what the
     nodes run today — zero version skew during/after migration).
   - Image: `provision/servonet/talos-1.14.5-arm64-turing-rk1.raw` (2.2 GB, downloaded
     2026-12-20). An `.xz` (103 MB) of the same build already existed — if that's what
     was uploaded to the TPI it is already correct; verify the file on the board
     (size/format + it must be the 1.14.5 build, schematic 00338ef3).
3. volsync restore test — see Phase 0 (passed).
4. etcd defrag — done 2026-12-19 (see Why).

## Per-node migration (suggested order: tom-7110 → tom-c86c → tom-44dd)

**STATUS 2026-12-21 ~00:30 UTC: ALL THREE NODES DONE ✅ (7110, c86c, 44dd).**
All nodes run NVMe system volumes (p1-p4) with OSDs on carved p5; 44dd's
pre-wipe-before-reflash gave clean first-boot provisioning (no hollow state,
no intervention). Final state: 3/3 OSDs up, backfill converging to
active+clean. eMMC is now boot-only on every node. The 44dd pass also
confirmed: mon-b self-healed from empty store without deployment surgery,
etcd re-joined fresh via discovery after member removal (no orphan member).
Incident addendum at the bottom of this section covers the full outage
root-cause chain and the lessons below apply to any future node work.

### ⚠️ Incident lessons (2026-12-20, tom-7110 pass — apply to c86c/44dd passes)

1. **Pre-wipe the NVMe before reinstalling.** The old OSD's bluestore signatures make
   the installer's volume manager reject the disk ("no disks matched for volume … 1 has
   wrong format") and system volumes never provision. While the OLD node is still up
   (after its OSD is out+purged): `talosctl --nodes <ip> wipe disk nvme0n1`. On a
   already-booted node the volume manager live-reprovisions after the wipe (no reboot
   needed — verified on 7110). `install.wipe: true` only wipes the INSTALL disk (eMMC).
2. **Remove the tuppr taint before any rook storage-spec edit.** tuppr taints nodes
   `tuppr.home-operations.com/outdated:PreferNoSchedule` while an upgrade is pending;
   rook's node validation rejects ANY non-tolerated taint → "0 of the N storage nodes
   are valid" / "placement settings do not match" / OSDs never provision. Fix:
   `kubectl taint nodes --all tuppr.home-operations.com/outdated-` (+ operator restart
   if it doesn't pick up).
3. **rook 1.21.5 redeploys OSD pods (new activation init containers) when the
   CephCluster storage spec changes.** Their `ceph-volume` activate probes EVERY block
   device including RBD mappings — if the cluster is degraded at that moment, reads to
   rbd devices with inactive PGs hang in D-state forever → the redeployed OSD can never
   activate (deadlock: osd down → PGs inactive → rbd probe hang → osd can't return).
   **Only edit the storage spec when ≥2 OSDs are up and PGs are active.** If it happens
   anyway: `ceph osd pool set ceph-blockpool min_size 1` activates PGs on the surviving
   copy, unblocking the hung reads (revert to 2 as soon as the second OSD returns).
4. **Never wrap `talosctl reboot` in a timeout/kill the client mid-stream** — the task
   sequence aborts half-done (stopAllPods completed, reboot never ran): node left with
   kubelet down + etcd service Finished. And once pods are stuck in D-state,
   stopAllPods hangs → graceful reboot impossible even with `--mode force` → physical
   power cycle is the only way out.
5. etcd member removal + reflash works cleanly: 7110 rejoined as a voter within minutes
   (discovery), mon-a recovered by simply letting rook recreate the deployment (the
   fresh mon pod synced from the leader; no `ceph mon remove` needed — and note v20
   syntax is `ceph mon remove a`, bare name).
6. Partition map after provisioning (7110): p1 LOG 8G, p2 ETCD 16G, p3 KUBELET 64G,
   p4 CRI 256G (= the VolumeConfig maxes), p5 = OSD (remainder, ~610G). by-id
   `-partN` symlinks exist for partitions — usable in rook device specs.

### Procedure

tom-7110 first: it's the problem node (mon-a flapping 56x, was the crash-looper).
**Never run two nodes' migrations concurrently** — wait for `ceph -s`
`active+clean` + 3/3 mons + 3/3 etcd before starting the next.
Estimated ~1–1.5 h per node (two ~100 GiB Ceph rebalances dominate).

### Phase A — pre-flight (per node)

```sh
cd ~/Source/network && export TALOSCONFIG=$PWD/talosconfig KUBECONFIG=$PWD/kubeconfig
talosctl etcd snapshot ~/etcd-backups/pre-<node>-$(date +%Y%m%d-%H%M).db -n <leader-ip>
kubectl -n rook-ceph exec deploy/rook-ceph-tools -- ceph -s   # expect active+clean (warnings ok if muted)
kubectl get nodes   # all Ready
just servonet render-config <node> > /tmp/rendered.yaml   # must include the 4 VolumeConfig docs
```

### Phase B — take the OSD out of Ceph and purge it

```sh
# 1. map osd id -> node
kubectl -n rook-ceph exec deploy/rook-ceph-tools -- ceph osd tree
# 2. controlled out; wait for rebalance to finish (no backfill/recovery in ceph -s,
#    all PGs active+clean; ~100 GiB — expect 10-30 min)
kubectl -n rook-ceph exec deploy/rook-ceph-tools -- ceph osd out <osd-id>
watch -n 30 'kubectl -n rook-ceph exec deploy/rook-ceph-tools -- ceph -s'
# 3. git: remove this node's devices: entry from
#    cluster/apps/rook-ceph/rook-ceph/cluster/helmrelease.yaml (keep name: line or
#    drop the whole node entry), commit + push; flux reconciles and rook purges the OSD.
# 4. verify purge: ceph osd tree shows 2 OSDs; the node's disk is wiped by rook.
```

**Do not let the node rejoin Ceph with the old whole-disk device entry live**
(constraint 2). The entry comes back in Phase E pointing at the new partition.

### Phase C — drain, remove etcd member, reinstall

```sh
kubectl cordon <node>
kubectl drain <node> --ignore-daemonsets --delete-emptydir-data
talosctl etcd members -n <live-node>        # note this node's member ID
talosctl etcd remove-member <member-id> -n <live-node>
```

Reinstall via the usual media flow (TuringPi: `just servonet upload` / boot the node
from installer media, install to `/dev/mmcblk0` with the freshly rendered config).
Notes:
- Template has `install.wipe: false`. If the installer refuses to overwrite the
  existing eMMC layout, flip `wipe: true` for the reinstall pass (eMMC only — the
  NVMe was already wiped by the rook purge and gets re-carved by Talos at install).
- The install-time config must include the 4 VolumeConfig docs (the template already
  does; `render-config` includes them).

### Phase D — node returns: verify Talos side, recover the mon

```sh
kubectl get node <node>                                  # Ready (uncordon later, Phase E)
talosctl etcd members -n <live-node>                     # 3 members again
talosctl -n <node> get volumestatus                      # ETCD/CRI/KUBELET/LOG on /dev/nvme0n1p*
talosctl -n <node> mounts | grep nvme                    # partitions mounted
talosctl -n <node> usage -d 1 /var                       # a few GB, not 20+
talosctl -n <node> logs etcd --tail 300 | grep -c 'slow fdatasync'   # expect 0
```

Mon recovery (the wiped mon is on this node — check `ceph -s` mon quorum):
```sh
# if mon-X is missing from quorum or crash-looping on empty data dir:
kubectl -n rook-ceph exec deploy/rook-ceph-tools -- ceph mon remove mon-X
kubectl -n rook-ceph delete deploy rook-ceph-mon-X     # rook recreates; fresh mkfs + syncs from leader (~56 MB store)
# wait for 3 mons in quorum
```
If rook doesn't recreate the deployment automatically, follow rook's mon-recovery
docs; worst case is a manual `ceph-mon-mkfs` + keyring from the existing mon secret.
mgr/rgw on this node: rook recreates them (stateless / hostPath only).

### Phase E — carve the Ceph OSD partition, hand it back to rook

1. Inspect the disk (privileged pod pinned to the node; ceph image has sgdisk/parted,
   fallback `alpine` + `apk add parted`):
   ```sh
   kubectl run disk-inspect --rm -it --image=quay.io/ceph/ceph:v20.2.4 --restart=Never \
     --overrides='{"spec":{"nodeName":"<node>","containers":[{"name":"x","image":"quay.io/ceph/ceph:v20.2.4","command":["sleep","3600"],"securityContext":{"privileged":true},"volumeMounts":[{"name":"dev","mountPath":"/dev"}]}],"volumes":[{"name":"dev","hostPath":{"path":"/dev"}}]}}' \
     -- sgdisk -p /dev/nvme0n1
   ```
   Confirm: Talos partitions (ETCD/CRI/KUBELET/LOG) + one large free region.
2. Create the OSD partition in the free region (start/end sectors from the printout):
   `sgdisk -n <first-free>,0:<last> /dev/nvme0n1` → note the device (e.g. `/dev/nvme0n1p5`).
   Leave it raw — **no filesystem** (rook requires that). Check whether a
   `/dev/disk/by-id/nvme-*...-partN` symlink exists (Talos's by-id handling for
   partitions is unverified); prefer the by-id path if present, else the plain path.
3. Delete the inspect pod.
4. git: add the node's `devices:` entry back in helmrelease.yaml with the partition
   path; commit + push. Rook's prepare wipes/uses it, creates the OSD, `ceph osd in`.
5. Wait for rebalance back: `ceph -s` → 3 osds up/in, all PGs `active+clean`.
6. `kubectl uncordon <node>`; verify workloads: `kubectl get pods -A -o wide --field-selector spec.nodeName=<node> | grep -cv Running`.

### Phase F — node acceptance

- `talosctl -n <node> logs etcd --since 1h | grep -c 'slow fdatasync'` → 0 under load
- kube-system static pods stable (no restart churn) for ≥30 min
- Ceph `active+clean`, no `PG_DEGRADED`
- `/var` (eMMC) usage stable and small; CRI volume shows images landing on NVMe
  (`talosctl -n <node> usage` on the CRI mount)

## Rollback

- etcd: `~/etcd-backups/pre-*.db` per standard etcd snapshot-restore (keep until
  3 days after the last node).
- Ceph: data survives — the OSD is purged, not the pool; a failed node just stays
  out until its OSD is re-added (2-OSD degraded operation is writable, min_size=2).
- Config: `git revert` the machineconfig VolumeConfig commit to restore apply-config
  behavior on remaining nodes.
- A node that fails to reinstall: the other two carry the cluster; fix or redo that
  node before touching another.

## After all three nodes

- Delete pre-defrag/pre-node snapshots after ~3 days of stability.
- Consider re-tuning image GC (thresholds 55/60 now apply to a 256 GiB CRI volume —
  effectively no GC pressure; could raise or leave).
- Update `openebs-hostpath` expectations: local PVs (if ever created) still land on
  eMMC `/var`, which now has ~25 GB free again.
- Record final partition map per node in this file (partition numbers Talos picked,
  by-id partN availability) — future reinstalls need it.