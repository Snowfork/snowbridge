//! State proofs and update building, shared by the `pq-proofs` tool and the relayer.
pub mod capture;
pub mod mainnet;
pub mod ssz;
pub mod state;
use pq_light_client::*;
use std::collections::BTreeMap;

/// Votes of one slot: attester to signature, by attestation data.
pub type SlotVotes = BTreeMap<AttestationData, BTreeMap<u32, Signature>>;

/// Confirms `head` with the core votes of one slot, using the fewest signatures that pass: heaviest members first.
/// Also returns the share of the stake on duty that voted for it, in parts per million. None if it falls short.
pub fn confirm(cfg: &Config, store: &Store, head: Header, slot: u64, votes: &SlotVotes) -> Option<(SlotConfirmation, u64)> {
    let on_duty = store.on_duty(cfg, slot); let stake = |p: usize| store.members[p].effective_balance as u128;
    let total: u128 = on_duty.iter().map(|p| stake(*p)).sum();
    let mut have: BTreeMap<usize, (&AttestationData, &Signature)> = BTreeMap::new(); // one vote each, even from equivocators
    for (d, v) in votes.iter().filter(|(d, _)| d.beacon_block_root == head.root()) {
        for (i, s) in v { if let Ok(p) = store.members.binary_search_by_key(i, |m| m.index) { have.entry(p).or_insert((d, s)); } }
    }
    let share = have.keys().map(|p| stake(*p)).sum::<u128>() * 1_000_000 / total.max(1);
    let mut order: Vec<_> = have.into_iter().collect(); order.sort_by_key(|(p, _)| (std::cmp::Reverse(stake(*p)), *p));
    let (mut weight, mut groups) = (0, BTreeMap::<&AttestationData, BTreeMap<usize, Signature>>::new());
    for (p, (d, s)) in order {
        if weight * cfg.threshold.1 as u128 >= total * cfg.threshold.0 as u128 { break }
        weight += stake(p); groups.entry(d).or_default().insert(p, *s);
    }
    if weight == 0 || weight * (cfg.threshold.1 as u128) < total * cfg.threshold.0 as u128 { return None }
    let votes = groups.into_iter().map(|(d, g)| {
        let mut participation = vec![0; store.members.len().div_ceil(8)];
        for p in g.keys() { participation[p / 8] |= 1 << (p % 8) }
        Votes { data: *d, participation, signatures: g.into_values().collect() }
    }).collect();
    Some((SlotConfirmation { attested_header: head, votes }, share as u64))
}
