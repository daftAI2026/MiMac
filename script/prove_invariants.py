#!/usr/bin/env python3
"""Run python3 script/prove_invariants.py with z3-solver==4.13.4.0 installed.

These are arithmetic models of the named Go operations. Check the corresponding
Go properties as well, since the models do not verify compilation or I/O.
"""

from z3 import And, Bools, Implies, BitVec, BitVecs, BitVecVal, If, Ints, Not, Or, Solver, ULT, get_version_string, sat, unsat


def prove(label, assumptions, claim):
    solver = Solver()
    solver.set(timeout=20000)
    solver.add(*assumptions)
    if solver.check() != sat:
        raise SystemExit(f"{label}: assumptions inconsistent or undecided")
    solver.add(Not(claim))
    result = solver.check()
    print(label, result)
    if result != unsat:
        print(solver.model() if result == sat else solver.reason_unknown())
        raise SystemExit(1)


def timestamp():
    # dictationhistory/index.go. The fixed widths are 20 decimal digits for
    # unsigned seconds and 9 for nanoseconds. IDs break exact timestamp ties.
    a, b = BitVecs("a b", 64)
    high = BitVecVal(1 << 63, 64)
    prove("signed second order", [], (a < b) == ULT(a ^ high, b ^ high))
    prove("signed second inverse", [], ((a ^ high) ^ high) == a)
    s, ns, t, nt = Ints("s ns t nt")
    parts = [0 <= ns, ns < 10**9, 0 <= nt, nt < 10**9]
    prove("padded timestamp order", parts,
          (s * 10**9 + ns < t * 10**9 + nt) == Or(s < t, And(s == t, ns < nt)))


def pcm_ring():
    # audiosession/pcm_reader.go. Serialized operations on a nonempty int16
    # buffer with a 64-bit int. Each logical position needs at most one wrap.
    c, h, used, size, i, j = Ints("c h used size i j")
    ok = [0 < c, c <= 2**62 - 1, 0 <= h, h < c, 0 <= used, used <= c, 0 <= size, size < 2**63]

    def wrap(pos):
        return If(pos < c, pos, pos - c)

    tail = wrap(h + used)
    admit = ok + [size <= c - used]
    prove("append bounds", admit, And(0 <= tail, tail < c, used + size <= c, h + used < 2**63))
    first = If(size < c - tail, size, c - tail)
    prove("append copy spans", admit, And(0 <= first, first <= c - tail, 0 <= size - first, size - first <= tail))
    prove("append preserves unread cells", admit + [0 <= i, i < used, 0 <= j, j < size],
          wrap(h + i) != wrap(tail + j))
    prove("append FIFO placement", admit + [0 <= j, j < size], wrap(tail + j) == wrap(h + used + j))
    take = If(size < used, size, used)
    first = If(take < c - h, take, c - h)
    rest = If(size - first < used - first, size - first, used - first)
    prove("pop exact count and copy spans", ok,
          And(first + rest == take, 0 <= first, first <= c - h, 0 <= rest, rest <= h))
    prove("pop bounds", ok, And(0 <= wrap(h + take), wrap(h + take) < c, 0 <= used - take, used - take <= c))
    prove("pop FIFO remainder", ok + [0 <= i, i < used - take], wrap(wrap(h + take) + i) == wrap(h + take + i))


def pcm_growth():
    # ensureBackingLocked under the same serialized state as pcm_ring.
    # Logical capacity bounds admission, while physical storage may be empty.
    cap, old, head, used, n, initial, i = Ints("cap old head used n initial i")
    state = [0 < cap, cap < 2**62, 0 <= old, old <= cap, 0 <= used, used <= old,
             0 <= head, If(old == 0, head == 0, head < old), 0 <= initial, initial <= cap]
    need = used + n
    step = If(initial > 2 * old, initial, 2 * old)
    target = If(need > step, need, step)
    grown = If(cap < target, cap, target)
    grow = state + [0 < n, n <= cap - used, old < need]
    prove("admitted growth fits the unmodified logical bound", grow,
          And(0 < grown, old < grown, need <= grown, grown <= cap, 2 * old < 2**63))
    first = If(used < old - head, used, old - head)
    prove("growth copies two bounded spans into the new prefix", grow,
          And(0 <= first, head + first <= old, 0 <= used - first, used - first <= head, used < grown))
    source = If(i < first, head + i, i - first)
    prove("linearized prefix preserves cyclic order when storage grows", grow + [0 <= i, i < used],
          And(source >= 0, source < old, source == If(head + i < old, head + i, head + i - old)))
    prove("empty backing cannot reach the pop modulo", state + [old == 0], used == 0)


def press_ids():
    # adapters/xiaomi/reports.go. Zero means exhausted. A three-slot report
    # can add at most three unique usages. Wrapping after the last ID is legal.
    n = BitVec("next", 64)
    for k in range(4):
        rejects = Or(*[n + i == 0 for i in range(k)]) if k else False
        insufficient = Or(n == 0, ULT(~n, k - 1)) if k else False
        prove(f"press ID exhaustion k={k}", [], rejects == insufficient)


def retention():
    # dictationhistory/store.go. With newest-first ordering, fresh is the
    # length of the age-eligible prefix. A zero count limit is unbounded.
    length, limit, fresh, rank, keep = Ints("length limit fresh rank keep")
    valid = [0 <= fresh, fresh <= length, limit >= 0]
    target = If(And(limit > 0, limit < fresh), limit, fresh)
    remove = Or(And(limit > 0, keep > limit), keep > fresh)
    prove("retention loop decreases to target", valid + [0 <= keep, keep <= length], remove == (keep > target))
    prove("retention suffix", valid + [0 <= rank, rank < length],
          (rank < target) == And(rank < fresh, Or(limit == 0, rank < limit)))


def decoder():
    # adapters/xiaomi/atvv/decoder.go. Enclose all step table values and
    # index adjustments. TestEveryADPCMTransition checks the concrete table.
    p, index, step, change, delta = Ints("predictor index step change delta")
    valid = [-32768 <= p, p <= 32767, 0 <= index, index <= 88, 7 <= step, step <= 32767,
             -1 <= change, change <= 8, 0 <= delta, delta <= step / 8 + step / 4 + step / 2 + step]
    prove("IMA intermediate fits int32", valid, And(-(2**31) <= p - delta, p + delta < 2**31))
    prove("IMA index adjustment fits int", valid, And(-1 <= index + change, index + change <= 96))
    src, dst, i = Ints("src dst i")
    prove("IMA output pair fits", [0 <= i, i < src, src <= dst / 2, dst < 2**63],
          And(2 * i + 1 < dst, 2 * src < 2**63))



def dictation_gates():
    # internal/dictation/session.go, linearized at the mutex. The old flags
    # become observationally equivalent once a session settles. Invalid tokens
    # and rejected events stutter. The recovery result has its own recheck.
    draft, final, stop, recover, settle, publish, cancel, ignore = range(8)
    receiving, waiting, sealed, ready, closed = range(5)
    phase, event = Ints("phase event")
    stopped, received, claimed, settled, published = Bools("stopped received claimed settled published")

    def represents(p, s, f, r, w, h):
        return And(Implies(h, w), Implies(r, s), Not(And(f, s)),
                   p == If(h, closed, If(w, ready, If(Or(f, r), sealed, If(s, waiting, receiving)))))

    valid = [represents(phase, stopped, received, claimed, settled, published), draft <= event, event <= ignore]
    accept = And(Not(stopped), Not(received), Not(settled))
    take = And(stopped, Not(claimed), Not(settled))
    write = And(event == settle, Not(settled))
    emit = And(event == publish, settled, Not(published))
    prove("dictation initial relation", [], represents(receiving, False, False, False, False, False))
    prove("dictation gate equivalence", valid, And(
        accept == (phase == receiving), take == (phase == waiting),
        write == And(event == settle, phase != closed, phase != ready),
        emit == And(event == publish, phase == ready)))
    nxt = If(event == cancel, closed,
             If(And(event == settle, phase != closed, phase != ready), ready,
                If(And(event == publish, phase == ready), closed,
                   If(And(event == stop, phase == receiving), waiting,
                      If(Or(And(event == final, phase == receiving),
                            And(event == recover, phase == waiting)), sealed, phase)))))
    prove("dictation relation preserved for any next event", valid, represents(
        nxt, Or(stopped, And(accept, event == stop)), Or(received, And(accept, event == final)),
        Or(claimed, And(take, event == recover)), Or(settled, write, event == cancel),
        Or(published, emit, event == cancel)))
    prove("dictation no repeated settlement or publication", valid, And(
        Implies(phase == closed, nxt == closed), Implies(phase == ready, Or(nxt == ready, nxt == closed)),
        Implies(write, nxt == ready), Implies(Or(emit, event == cancel), nxt == closed)))
    prove("recovery completes only before settlement", valid + [claimed], (phase == sealed) == Not(settled))


def history_handoff():
    # cmd/mimac/dictation_history.go. One producer, a worker may concurrently
    # release older jobs. Closed queues reject the enqueue separately.
    cap = 64 << 20
    pending, released, samples = Ints("pending released samples")
    valid = [0 <= pending, pending <= cap, 0 <= released, released <= pending, 0 < samples, samples <= 8 << 20]
    fits = samples <= (cap - pending) / 2
    cost = samples * 2
    prove("history copy gate exact, including odd remaining bytes", valid,
          fits == (cost + pending <= cap))
    reserved = pending - released + If(fits, cost, 0)
    prove("history enqueue and finish conserve budget", valid,
          And(0 <= reserved, reserved <= cap, reserved - If(fits, cost, 0) == pending - released))
    prove("history PCM size fits signed int32", valid, And(0 < cost, cost + pending < 2**31))


def history_queue():
    # dictation_history.go, linearized under q.mu. One worker takes the head
    # and finishes that same job once. A zero-byte metadata job still counts.
    cap = 64 << 20
    slots, queued, held, cost, pending, op = Ints("slots queued held cost pending op")
    closed, running = Bools("closed running")
    def valid(n, q, h, p, busy):
        return And(n >= 0, q >= 0, h >= 0, p == q + h, p <= cap,
                   Implies(n == 0, q == 0), Implies(Not(busy), h == 0))

    enqueue, take, finish, close = [op == i for i in range(4)]
    accept = And(enqueue, Not(closed), cost >= 0, cost <= cap - pending)
    # A legal head must carry the entire queued byte count when it is last.
    step = [valid(slots, queued, held, pending, running), 0 <= op, op < 4,
            Implies(take, And(Not(running), slots > 0, 0 <= cost, cost <= queued,
                              Implies(slots == 1, cost == queued))),
            Implies(finish, running)]
    n = slots + If(accept, 1, 0) - If(take, 1, 0)
    q = queued + If(accept, cost, 0) - If(take, cost, 0)
    h = If(take, cost, If(finish, 0, held))
    p = pending + If(accept, cost, 0) - If(finish, held, 0)
    busy = Or(take, And(running, Not(finish)))
    prove("history queue initially valid", [], valid(0, 0, 0, 0, False))
    prove("history queue invariant preserved by each operation", step, valid(n, q, h, p, busy))
    prove("history close and rejected writes preserve work", step + [Or(close, And(enqueue, Not(accept)))],
          And(n == slots, q == queued, h == held, p == pending, busy == running))
    # Eventual drain additionally needs worker progress and terminating jobs.
    rank = lambda length, active: 2 * length + If(active, 1, 0)
    prove("each worker step after close decreases remaining work", step + [closed, Or(take, finish)],
          And(rank(n, busy) >= 0, rank(n, busy) == rank(slots, running) - 1))
    prove("closed queue never regains work", step + [closed, enqueue],
          And(Not(accept), rank(n, busy) == rank(slots, running)))


def mapping_lease():
    # voice_lease.go. Values represent entire entry equivalence classes, -1
    # means missing. Duplicate sources are rejected before this operation.
    # other_ok is the conjunction of all other sources' ownership checks.
    start, live, owned = Ints("start live owned")
    managed, other_ok = Bools("managed other_ok")
    valid = [start >= -1, live >= -1, owned >= 0]
    def restore(value):
        same = value == start
        replace = And(managed, Not(same), value == owned)
        commit = And(other_ok, Or(Not(managed), same, replace))
        return commit, If(And(commit, replace), start, value)
    commit, out = restore(live)
    prove("lease unmanaged fields and conflicts preserved", valid,
          Implies(Or(Not(managed), Not(other_ok), And(live != owned, live != start)), out == live))
    prove("lease conflict aborts the whole plan", valid + [managed, live != owned, live != start], Not(commit))
    again, twice = restore(out)
    prove("lease successful restore is idempotent", valid + [commit],
          And(again, twice == out, out == If(managed, start, live)))
    # Deleting entries in a single forward pass preserves order between kept rows.
    i, j, before, between = Ints("i j before between")
    prove("lease surviving entries retain relative order",
          [0 <= i, i < j, 0 <= before, before <= i, 0 <= between, between < j - i],
          And(0 <= i - before, i - before < j - before - between))


def raster_bounds():
    # material.go caps the positive dimensions before software.go flattens
    # them. All intermediate positions here also fit a signed 32-bit int.
    x, y, w, h, channel = Ints("x y w h channel")
    pixel = [0 < w, w <= 1024, 0 < h, h <= 768, 0 <= x, x < w, 0 <= y, y < h,
             0 <= channel, channel < 4]
    offset = (y * w + x) * 4 + channel
    prove("software RGBA write within allocation", pixel,
          And(0 <= offset, offset < 4 * w * h, 4 * w * h < 2**31))
    cols, rows, col, row = Ints("cols rows col row")
    grid = [0 < cols, cols <= 1024, 0 < rows, rows <= 1024 / cols,
            0 <= col, col < cols, 0 <= row, row < rows]
    index = row * cols + col
    prove("dot grid fits fixed storage", grid,
          And(0 <= index, index < rows * cols, rows * cols <= 1024))
    other_row, other_col = Ints("other_row other_col")
    prove("distinct grid cells do not alias", grid + [
        0 <= other_row, other_row < rows, 0 <= other_col, other_col < cols,
        Or(row != other_row, col != other_col)], index != other_row * cols + other_col)


def retry_budget():
    # remote_reservation_retry.go. The dispatcher can be late. Each callback
    # must still be in its original epoch and before the absolute deadline.
    start, i, now = Ints("start i now")
    delays = [ms * 1_000_000 for ms in (50, 100, 200, 400, 800)]
    deadline = start + 2_000_000_000  # nanoseconds
    delay = sum(If(i == k, value, 0) for k, value in enumerate(delays))
    allowed = [0 <= i, i < len(delays), start <= now, now + delay < deadline]
    prove("retry schedule strictly advances within the original budget", allowed,
          And(now < now + delay, now + delay < deadline, 0 <= len(delays) - (i + 1),
              len(delays) - (i + 1) < len(delays) - i))
    lag = Ints("lag0 lag1 lag2 lag3 lag4")
    due = start + sum(delays) + sum(lag)
    prove("retry sequence must leave a positive deadline margin",
          [*(v >= 0 for v in lag), due < deadline], sum(lag) <= 449_999_999)
    prove("a timer due at expiry cannot execute even with zero lag",
          [now + delay == deadline, lag[0] >= 0], now + delay + lag[0] >= deadline)

    generation, epoch, current_generation, current_epoch = BitVecs("gen epoch new_gen new_epoch", 64)
    sent, active = Ints("sent_slot active_slot")
    pending, armed = Bools("waiting armed")
    claim = And(pending, armed, generation == current_generation, epoch == current_epoch, sent == active)
    prove("cancel and immediate re-enable fence queued retries",
          [generation == current_generation, current_epoch == epoch + 2], Not(claim))
    prove("no older slot consumes any later timer in the same epoch",
          [epoch == current_epoch, 1 <= sent, sent < active, active <= len(delays)], Not(claim))
    still_armed = And(armed, Not(claim))
    prove("a matching timer can be claimed only once", [claim], Not(still_armed))
    prove("a stale post preserves the current timer", [Not(claim)], still_armed == armed)

    seq, current_seq, queued = BitVecs("seq current_seq queued", 64)
    take = And(seq == current_seq, generation == queued, generation != 0)
    remaining = If(take, BitVecVal(0, 64), queued)
    prove("a claimed reservation cannot be replayed after cleanup",
          [take], remaining != generation)
    prove("a stale queue sequence cannot consume the next reservation",
          [seq != current_seq], remaining == queued)


def direct_write():
    # AX writes only. Input changes are represented by observable counter
    # differences. This does not model OS delivery or atomicity after the check.
    start, ready, sampled, deadline = Ints("start ready sampled deadline")
    keys, buttons, k2, b2 = BitVecs("keys buttons keys2 buttons2", 32)
    ok, readback = Bools("prepare_ok readback_match")
    sent = And(ok, keys == k2, buttons == b2, sampled < deadline)
    confirmed = And(sent, readback)
    order = [start <= ready, ready <= sampled, start < deadline]
    prove("input during AX preparation fences both selected text write paths",
          order + [Or(keys != k2, buttons != b2)], Not(sent))
    prove("an expired final sample never admits a first AX write",
          order + [deadline <= sampled], Not(sent))
    prove("a matching readback cannot resurrect an unsent write",
          order + [readback, Not(sent)], Not(confirmed))


def plugin_graph():
    # Four topologically numbered modules. All six possible edges, every
    # dependency-closed active subset and every set of failed stops are free.
    n = 4
    edge = {(i, j): Bools(f"edge_{i}_{j}")[0] for i in range(n) for j in range(i)}
    active = Bools("active0 active1 active2 active3")
    fail = Bools("fail0 fail1 fail2 fail3")
    invariant = [Implies(And(active[i], edge[i, j]), active[j]) for i, j in edge]
    # Independent path closure versus a single reverse traversal.
    reach = dict(edge)
    for k in range(n):
        for i, j in edge:
            if i > k > j:
                reach[i, j] = Or(reach[i, j], And(reach[i, k], reach[k, j]))

    retained = list(active)
    guards, ownership, order = [], [], []
    for j in reversed(range(n)):
        later = range(j + 1, n)
        direct = Or(*[And(active[i], edge[i, j]) for i in later])
        any_path = Or(*[And(active[i], reach[i, j]) for i in later])
        guards.append(direct == any_path)
        for i in later:
            order.append(Implies(And(active[i], reach[i, j]), Or(*[
                And(active[k], edge[k, j]) for k in range(j + 1, i + 1)])))
        pinned = Or(*[And(retained[i], edge[i, j]) for i in later])
        retained[j] = And(active[j], Or(fail[j], pinned))
        expected = Or(And(active[j], fail[j]), *[
            And(active[i], fail[i], reach[i, j]) for i in later])
        ownership.append(retained[j] == expected)
    prove("direct pins detect every active path", invariant, And(*guards))
    prove("earliest dependent is a direct edge", invariant, And(*order))
    prove("reverse cleanup retains exactly the failed dependency cones",
          invariant, And(*ownership))


def lifecycle_claims():
    # A newer physical edge advances the per-device gate before slot lookup.
    last, pending, incoming = BitVecs("last pending incoming", 64)
    valid = [pending == last, ULT(last, incoming)]
    survives = Not(ULT(pending, incoming))
    prove("superseded candidate cannot occupy the deferred slot", valid, Not(survives))
    prove("unadvanced gate preserves a different held candidate",
          [pending == last, ULT(incoming, last)], survives)

    busy, active, same, canceled, ready = Bools("busy active same canceled ready")
    accept = And(busy, same)
    after_busy = And(busy, Not(accept))
    after_cancel = If(accept, And(canceled, Not(ready)), canceled)
    prove("notification reentry cannot claim a completed discovery",
          [accept, active], Not(And(after_busy, same)))
    prove("stale callback preserves discovery and cancellation",
          [Not(same)], And(after_busy == busy, after_cancel == canceled))
    prove("successful asset completion supersedes a cancellation request",
          [accept, canceled, ready], Not(after_cancel))

    # A failed native close leaves release rights, never insertion rights.
    retained, revoked, failed = Bools("retained revoked failed")
    def close(owned, blocked, fails):
        return And(owned, fails), Or(blocked, owned)

    owned, blocked = close(retained, revoked, failed)
    prove("first close consumes write rights regardless of result",
          [retained], And(blocked, owned == failed))
    retried, still_blocked = close(owned, blocked, False)
    prove("successful cleanup after failure cannot reopen delivery",
          [retained, failed], And(Not(retried), still_blocked))


if __name__ == "__main__":
    print("Z3", get_version_string())
    timestamp()
    pcm_ring()
    pcm_growth()
    press_ids()
    retention()
    decoder()
    dictation_gates()
    history_handoff()
    history_queue()
    mapping_lease()
    raster_bounds()
    retry_budget()
    direct_write()
    plugin_graph()
    lifecycle_claims()
