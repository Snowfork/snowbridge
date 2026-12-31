//! A made-up update at mainnet size: today's validators, given PQ keys, in a PQ state with a core picked by
//! EIP-8558's size and balance rule. Signatures are real.
use crate::{confirm, ssz::{T, join}, state::*};
use lean_xmss::{LeanXmssExpandedSecretKey, sign};
use pq_light_client::*;
use rayon::prelude::*;
use sha2::{Digest, Sha256};
use std::{cmp::Reverse, collections::BTreeMap};
const CORE: usize = 7168; const ORBIT: usize = 1024;

fn h(tag: &str, i: u64) -> [u8; 32] { Sha256::new().chain_update(tag).chain_update(i.to_le_bytes()).finalize().into() }
fn secret(i: u32) -> LeanXmssExpandedSecretKey { LeanXmssExpandedSecretKey::pruned(&h("key", i as u64), 0..=0).expect("key") }

/// `leave`: members replaced between the two epochs. `resize`: members whose balance changes.
pub fn build(path: &str, threshold: (u64, u64), leave: usize, resize: usize) -> (Config, CoreSnapshot, Vec<Update>, Vec<crate::capture::MessageProof>) {
    let s = std::fs::read(path).unwrap(); let off = |o: usize| u32::from_le_bytes(s[o..o + 4].try_into().unwrap()) as usize;
    let o = 8 + 32 + 8 + 16 + 112 + 2 * 8192 * 32 + 4 + 72 + 4 + 8; // offset of `validators` in the pre-Gloas state
    let old: Vec<&[u8]> = s[off(o)..off(o + 4)].chunks(121).collect();
    let epoch = n8(&s[40..]) / 32; let slot = epoch * 32 + 1;
    let mut rank: Vec<(Reverse<u64>, [u8; 32], u32)> = old.iter().enumerate().filter(|(_, v)| v[88] == 0 && n8(&v[97..]) <= epoch && n8(&v[105..]) == u64::MAX)
        .map(|(i, v)| (Reverse(n8(&v[80..])), h("tie", i as u64), i as u32)).collect();
    rank.sort();
    let ids: Vec<u32> = rank.iter().map(|r| r.2).collect();
    let (now, next) = (ids[..CORE].to_vec(), ids[leave..CORE + leave].to_vec());
    let orbit = |e: u64| { let mut o: Vec<_> = ids[CORE + leave..].iter().map(|i| (h("orbit", (*i as u64) << 20 | e & 0xfffff), *i)).collect(); o.sort(); let mut o: Vec<u32> = o[..ORBIT].iter().map(|x| x.1).collect(); o.sort(); o };
    let pks: BTreeMap<u32, [u8; 40]> = ids[..CORE + leave].par_iter().map(|i| (*i, secret(*i).public_key().to_bytes())).collect();
    println!("{} validators in the registry, epoch {epoch}, {} core keys made", old.len(), pks.len());

    let p = Preset { slots_per_epoch: 32, historical_root: 8192, historical_vector: 65536, slashings_vector: 8192, ptc: 512 };
    let schema = beacon_state(&p);
    let set = |e: u64, core: &[u32]| {
        let list = |l: &[u32]| (l.iter().flat_map(|i| (*i as u64).to_le_bytes()).collect(), true);
        join(&[(e.to_le_bytes().to_vec(), false), list(core), list(&orbit(e)), ((ids.len() - CORE).to_le_bytes().to_vec(), false)])
    };
    let make = |slot: u64, finalized: H, resized: &[u32]| {
        let mut validators = Vec::with_capacity(old.len() * 153);
        for (i, v) in old.iter().enumerate() {
            let mut key = [0; 40]; key[..32].copy_from_slice(&h("other", i as u64));
            validators.extend(pks.get(&(i as u32)).unwrap_or(&key)); validators.extend([h("vrf", i as u64).as_slice(), &[0; 8]].concat()); validators.extend(&v[48..80]);
            let b = n8(&v[80..]); validators.extend((if resized.contains(&(i as u32)) { b - 1_000_000_000 } else { b }).to_le_bytes()); validators.extend(&v[88..]);
        }
        let mut sets = [(vec![], true), (vec![], true), (vec![], true)];
        for (e, core) in [(epoch - 1, &now), (epoch, &now), (epoch + 1, &next)] { sets[e as usize % 3].0 = set(e, core); }
        let mix = |n: usize| (0..n as u64).flat_map(|i| h("mix", i)).collect::<Vec<u8>>();
        let T::ProgressiveContainer(f) = &schema else { unreachable!() };
        let n = old.len();
        let parts: Vec<_> = f.iter().map(|(name, t, _)| (match *name {
            "slot" => slot.to_le_bytes().to_vec(), "validators" => std::mem::take(&mut validators), "balances" | "inactivity_scores" => vec![1; 8 * n],
            "previous_epoch_participation" | "current_epoch_participation" => vec![7; n], "block_roots" | "state_roots" => mix(p.historical_root), "randao_mixes" => mix(p.historical_vector),
            "finalized_checkpoint" => [(epoch - 2).to_le_bytes().as_slice(), &finalized.0].concat(), "attesting_sets" => join(&sets), _ => t.empty(),
        }, t.size().is_none())).collect();
        State::new(&p, join(&parts))
    };
    let head = |slot, st: &State| Header { slot, proposer_index: 1, parent_root: B(h("parent", slot)), state_root: st.tree.root, body_root: B(h("body", slot)) };
    let cfg = Config { slots_per_epoch: 32, epochs_per_historical_vector: 65536, slots_per_historical_root: 8192, shuffle_rounds: 90, max_committees_per_slot: 64, target_committee_size: 128,
        genesis_validators_root: B(s[8..40].try_into().unwrap()), fork_version: B([0xef, 0, 0, 0]), threshold };
    // One state serves as the trusted one, the finalized one and, with the changed balances, the confirmed one.
    let st = make(slot, H::default(), &[]); let trusted = head(slot, &st); let snapshot = st.snapshot(&cfg, trusted);
    let store = Store::new(&cfg, &snapshot).expect("snapshot"); let (finalized, block_roots) = (head(slot + 1, &st), st.block_roots());
    drop(st); // each tree takes gigabytes
    let confirmed = make(slot + 2, finalized.root(), &next[..resize]); let attested = head(slot + 2, &confirmed);
    // Take the slot of the epoch that needs the most signatures.
    let count = |c: &SlotConfirmation| c.votes.iter().map(|v| v.signatures.len()).sum::<usize>();
    let vote = |slot: u64, real: bool| {
        let data = AttestationData { slot, index: 0, beacon_block_root: attested.root(), source: Checkpoint { epoch: epoch - 1, root: B(h("s", 0)) }, target: Checkpoint { epoch, root: B(h("t", 0)) } };
        let mut m = [0; 40]; m[..32].copy_from_slice(&data.signing_root(&cfg).0);
        let sigs = store.on_duty(&cfg, slot).par_iter().map(|p| { let i = store.members[*p].index; (i, if real { B(sign(&secret(i), &m, 0).to_bytes()) } else { B::default() }) }).collect();
        confirm(&cfg, &store, attested, slot, &BTreeMap::from([(data, sigs)])).unwrap().0
    };
    let worst = (attested.slot..(epoch + 1) * 32).max_by_key(|s| count(&vote(*s, false))).unwrap();
    let confirmation = vote(worst, true);
    let update = Update { confirmation, finality: Some(confirmed.finality(finalized, block_roots)), next_core: Some(confirmed.set_proof(&cfg, epoch + 1, &store.members)) };
    println!("slot {worst}: {} signatures; {} members supplied for the next core", count(&update.confirmation), update.next_core.as_ref().unwrap().members.len());
    (cfg, snapshot, vec![update], vec![])
}
