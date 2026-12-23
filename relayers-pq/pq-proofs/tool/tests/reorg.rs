//! The client takes the next core from a confirmed block that isn't final yet. What if Ethereum drops that block?
//! A made-up small chain that forks, with real signatures.
use lean_xmss::{LeanXmssExpandedSecretKey, sign};
use pq_light_client::{Error::*, *};
use pq_proofs::{SlotVotes, confirm, ssz::{T, join}, state::*};
use std::collections::BTreeMap;

const SPE: u64 = 8; const E: u64 = 10; const VALIDATORS: u32 = 96;
const P: Preset = Preset { slots_per_epoch: SPE as usize, historical_root: 64, historical_vector: 64, slashings_vector: 64, ptc: 16 };

fn h(tag: &str, i: u64) -> [u8; 32] { merkle::sha256(&[tag.as_bytes(), &i.to_le_bytes()].concat()) }
fn secret(i: u32) -> LeanXmssExpandedSecretKey { LeanXmssExpandedSecretKey::pruned(&h("key", i as u64), 0..=0).expect("key") }
fn cfg() -> Config {
    Config { slots_per_epoch: SPE, epochs_per_historical_vector: 64, slots_per_historical_root: 64, shuffle_rounds: 10, max_committees_per_slot: 4, target_committee_size: 4,
        genesis_validators_root: B(h("genesis", 0)), fork_version: B([1, 0, 0, 0]), threshold: (2, 3) }
}
/// A branch splits off in epoch `since`: RANDAO from then on is its own, and so are the sets picked with it, from
/// `since + 2`. Everything before is shared.
#[derive(Clone, Copy)]
struct Branch { name: u64, since: u64 }
impl Branch {
    fn mix(&self, e: u64) -> [u8; 32] { if e < self.since { h("mix", e) } else { h("mix", self.name << 32 | e) } }
    /// 64 members, a few of them replaced on this branch.
    fn core(&self, e: u64) -> Vec<u32> { let first = if e < self.since + 2 { 0 } else { 4 * self.name as u32 }; (first..first + 64).collect() }
    /// A block and its state.
    fn block(&self, slot: u64, finalized: H) -> (Header, State) {
        let e = slot / SPE; let schema = beacon_state(&P); let T::ProgressiveContainer(fields) = &schema else { unreachable!() };
        let list = |l: &[u32]| (l.iter().flat_map(|i| (*i as u64).to_le_bytes()).collect::<Vec<u8>>(), true);
        let mut sets = vec![(vec![], true); 3];
        for e in e - 1..=e + 1 { sets[e as usize % 3].0 = join(&[(e.to_le_bytes().to_vec(), false), list(&self.core(e)), list(&(80..96).collect::<Vec<_>>()), (vec![0; 8], false)]) }
        let validators = || (0..VALIDATORS).flat_map(|i| [secret(i).public_key().to_bytes().as_slice(), &[0; 72], &32_000_000_000u64.to_le_bytes(), &[0; 33]].concat()).collect();
        let parts: Vec<_> = fields.iter().map(|(name, t, _)| (match *name {
            "slot" => slot.to_le_bytes().to_vec(), "validators" => validators(), "attesting_sets" => join(&sets),
            "randao_mixes" => (0..64).flat_map(|i| self.mix((e & !63) + i - if i > e % 64 { 64 } else { 0 })).collect(),
            "finalized_checkpoint" => [(e - 2).to_le_bytes().as_slice(), &finalized.0].concat(), _ => t.empty(),
        }, t.size().is_none())).collect();
        let st = State::new(&P, join(&parts));
        (Header { slot, proposer_index: self.name, parent_root: B(h("parent", slot)), state_root: st.tree.root, body_root: B(h("body", self.name)) }, st)
    }
    /// The client as it is for someone who followed this branch.
    fn store(&self, e: u64) -> Store { let (head, st) = self.block(e * SPE, H::default()); Store::new(&cfg(), &st.snapshot(&cfg(), head)).unwrap() }
    /// Everyone on duty on this branch votes for `head` in `slot`.
    fn votes(&self, head: &Header, slot: u64) -> SlotVotes {
        let e = slot / SPE; let cp = |e| Checkpoint { epoch: e, root: B(h("checkpoint", e)) };
        let data = AttestationData { slot, index: 0, beacon_block_root: head.root(), source: cp(e - 1), target: cp(e) };
        let mut m = [0; 40]; m[..32].copy_from_slice(&data.signing_root(&cfg()).0);
        let store = self.store(e);
        let votes = store.on_duty(&cfg(), slot).into_iter().map(|p| store.members[p].index).map(|i| (i, B(sign(&secret(i), &m, 0).to_bytes()))).collect();
        BTreeMap::from([(data, votes)])
    }
    /// The update a relayer on this branch sends for the epoch of `slot`: finality, and the next core.
    fn update(&self, slot: u64) -> Update {
        let (e, cfg) = (slot / SPE, cfg());
        let (fin, fin_state) = self.block((e - 2) * SPE, H::default()); let (head, st) = self.block(slot, fin.root());
        let store = self.store(e); let (confirmation, _) = confirm(&cfg, &store, head, slot, &self.votes(&head, slot)).unwrap();
        Update { confirmation, finality: Some(st.finality(fin, fin_state.block_roots())), next_core: Some(st.set_proof(&cfg, e + 1, &store.members)) }
    }
}

/// The dropped block and its replacement split in an earlier epoch, so they disagree on the next core. The client is
/// stuck on the dropped one until it is given a new checkpoint, but it hasn't finalized anything wrong.
#[test]
fn reorg_into_an_earlier_epoch_needs_a_new_checkpoint() {
    let cfg = cfg();
    let (dropped, kept) = (Branch { name: 1, since: E - 1 }, Branch { name: 2, since: E - 1 });
    // Both branches agree on the core of epoch E, so either can convince the client.
    let mut client = dropped.store(E); assert_eq!(client, kept.store(E));
    assert!(client.clone().apply(&cfg, &kept.update(E * SPE + 2)).is_ok());
    let fin = client.apply(&cfg, &dropped.update(E * SPE + 1)).unwrap().unwrap();
    assert_eq!(client, dropped.store(E + 1)); assert_ne!(client, kept.store(E + 1));
    assert_eq!(fin.root(), Branch { name: 1, since: E }.block((E - 2) * SPE, H::default()).0.root());
    assert!(fin.slot / SPE < dropped.since, "finalized before the split");

    // Ethereum carries on with the other branch.
    let stuck = client.clone();
    assert_eq!(client.apply(&cfg, &kept.update(E * SPE + 2)), Err(WrongVote), "can't redo epoch E");
    for slot in (E + 1) * SPE..(E + 2) * SPE {
        assert_eq!(client.apply(&cfg, &kept.update(slot)), Err(NotOnDuty), "slot {slot}");
        // Nor do the votes of those who happen to be on duty on both branches suffice.
        let head = kept.block(slot, H::default()).0; let mut votes = kept.votes(&head, slot);
        let on: Vec<u32> = client.on_duty(&cfg, slot).into_iter().map(|p| client.members[p].index).collect();
        votes.values_mut().for_each(|v| v.retain(|i, _| on.contains(i)));
        assert!(confirm(&cfg, &client, head, slot, &votes).is_none(), "slot {slot}");
    }
    assert_eq!(client, stuck);

    // A checkpoint on the other branch, as `force_checkpoint` sets it, gets the client going again.
    let (head, st) = kept.block((E + 1) * SPE, H::default());
    client = Store::new(&cfg, &st.snapshot(&cfg, head)).unwrap();
    assert!(client.apply(&cfg, &kept.update((E + 1) * SPE + 3)).is_ok()); assert_eq!(client, kept.store(E + 2));
}

/// The dropped block and its replacement split within the epoch. The next core was settled before that, so the client
/// carries on. `capture::build` checks on devnet states that the next core stays the same throughout an epoch.
#[test]
fn reorg_within_an_epoch_is_harmless() {
    let cfg = cfg();
    let (dropped, kept) = (Branch { name: 1, since: E }, Branch { name: 2, since: E });
    let (gone, there) = (dropped.update(E * SPE + 1), kept.update(E * SPE + 2));
    assert_ne!(gone.confirmation.attested_header.state_root, there.confirmation.attested_header.state_root);
    let mut client = dropped.store(E); client.apply(&cfg, &gone).unwrap();
    for e in E + 1..E + 4 { assert!(client.apply(&cfg, &kept.update(e * SPE + 1)).is_ok(), "epoch {e}"); assert_eq!(client, kept.store(e + 1)) }
}
