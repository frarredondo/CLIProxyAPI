# Quota-aware routing

Set the following in the YAML configuration of a build from this branch.
The legacy management strategy picker and TUI cannot select this option.

```yaml
routing:
  strategy: quota-aware
  session-affinity: true
  session-affinity-ttl: 1h
  session-affinity-subagents: true
  session-affinity-rebind-on: quota
```

Session affinity keeps an eligible conversation on its account as reset times change.
The optional `quota` rebind policy preserves the original binding through transient
failures. The selector ranks new bindings and failover candidates after the usual
model, cooldown, priority and transport checks.

1. Use the latest response observations from each account. Claude supplies five-hour
   and weekly windows. Codex supplies primary and secondary windows and may supply
   additional limits whose names match the requested model.
2. Prefer accounts with capacity across all observed live windows. If all appear
   spent, leave enforcement to the proxy's existing cooldown and retry rules.
3. Choose the earliest future reset. For equal resets prefer the account with the
   most remaining capacity in its tightest window. Rotate exact ties.
4. Include accounts without usable data in the rotation alongside the best known
   accounts. This lets new accounts acquire observations without sending requests
   to accounts known to reset later. Each window expires at its own reset time.
   Pools without supported quota signals use ordinary rotation.

With complete data, one account can receive every new session until its quota
runs out or another account ranks higher. A rate limit can still trigger a retry.
Additional Codex limits require an exact model name match (ignoring case and
thinking suffixes). Aliases and prefixes may prevent a match. Matching limits
are evaluated alongside base limits. A Codex group denial expires at its first
reset, while an individually exhausted window remains spent until its own reset.
Future-dated observations are treated as unknown. Accounts that never report
quota keep an equal share of rotation alongside the best known accounts.

The selector makes no extra provider calls. A cold start may require several new
sessions before all accounts have usable observations. Activity outside this proxy
can make those observations inaccurate. The strategy does not require request
logging, dashboard statistics or a database. Switch back to `round-robin` to
disable it.
