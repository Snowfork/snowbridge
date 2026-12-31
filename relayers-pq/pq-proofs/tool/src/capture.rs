//! Reads a devnet capture (see ../orb-devnet-0/capture.sh) and builds one update per epoch from it.
use crate::{SlotVotes, confirm, state::*};
use pq_light_client::*;
use serde_json::Value;
use std::{collections::BTreeMap, fs};

pub fn num(v: &Value) -> u64 { v.as_str().and_then(|s| s.parse().ok()).unwrap_or_else(|| panic!("not a number: {v}")) }
pub fn hx(v: &Value) -> Vec<u8> { hex::decode(v.as_str().unwrap().trim_start_matches("0x")).unwrap() }
pub fn fixed<const N: usize>(v: &Value) -> B<N> { B(hx(v).try_into().unwrap()) }
fn set_bits(v: &Value) -> Vec<bool> { hx(v).iter().flat_map(|b| (0..8).map(move |i| b >> i & 1 == 1)).collect() }
pub fn header(v: &Value) -> Header {
    Header { slot: num(&v["slot"]), proposer_index: num(&v["proposer_index"]), parent_root: fixed(&v["parent_root"]), state_root: fixed(&v["state_root"]), body_root: fixed(&v["body_root"]) }
}
fn attestation_data(v: &Value) -> AttestationData {
    let cp = |c: &Value| Checkpoint { epoch: num(&c["epoch"]), root: fixed(&c["root"]) };
    AttestationData { slot: num(&v["slot"]), index: num(&v["index"]), beacon_block_root: fixed(&v["beacon_block_root"]), source: cp(&v["source"]), target: cp(&v["target"]) }
}

/// State sizes from the beacon API's `config/spec`.
pub fn preset(spec: &Value) -> Preset {
    let s = |k: &str| num(&spec[k]);
    assert_eq!(s("MIN_SEED_LOOKAHEAD"), gindex::MIN_SEED_LOOKAHEAD);
    Preset { slots_per_epoch: s("SLOTS_PER_EPOCH") as usize, historical_root: s("SLOTS_PER_HISTORICAL_ROOT") as usize, historical_vector: s("EPOCHS_PER_HISTORICAL_VECTOR") as usize,
        slashings_vector: s("EPOCHS_PER_SLASHINGS_VECTOR") as usize, ptc: s("PTC_SIZE_PQ") as usize }
}
/// The client's chain parameters from `config/spec` and any state of the chain.
pub fn chain_config(spec: &Value, st: &State, threshold: (u64, u64)) -> Config {
    let s = |k: &str| num(&spec[k]);
    Config { slots_per_epoch: s("SLOTS_PER_EPOCH"), epochs_per_historical_vector: s("EPOCHS_PER_HISTORICAL_VECTOR"), slots_per_historical_root: s("SLOTS_PER_HISTORICAL_ROOT"), shuffle_rounds: s("SHUFFLE_ROUND_COUNT") as u8,
        max_committees_per_slot: s("MAX_COMMITTEES_PER_SLOT"), target_committee_size: s("TARGET_COMMITTEE_SIZE"),
        genesis_validators_root: B(st.field("genesis_validators_root").try_into().unwrap()), fork_version: B(st.field("fork")[4..8].try_into().unwrap()), threshold }
}
/// Adds the votes in a block (`message` of the beacon API's JSON) to `votes`, by slot. `duties` gives an epoch's
/// committee seed and attesters, core and orbit; votes of epochs it doesn't know are skipped.
pub fn add_votes(cfg: &Config, block: &Value, duties: impl Fn(u64) -> Option<(H, Vec<u32>)>, votes: &mut BTreeMap<u64, SlotVotes>) {
    for a in block["body"]["attestations"].as_array().unwrap() {
        let data = attestation_data(&a["data"]);
        let Some((seed, active)) = duties(data.slot / cfg.slots_per_epoch) else { continue };
        let chosen = set_bits(&a["committee_bits"]);
        let mut who: Vec<u32> = committees(cfg, &seed, active, data.slot).into_iter().enumerate().filter(|(i, _)| chosen[*i]).flat_map(|x| x.1)
            .zip(set_bits(&a["aggregation_bits"])).filter(|x| x.1).map(|x| x.0).collect();
        who.sort();
        let sigs = a["signature"].as_array().unwrap(); assert_eq!(who.len(), sigs.len());
        votes.entry(data.slot).or_default().entry(data).or_default().extend(who.into_iter().zip(sigs.iter().map(fixed)));
    }
}

/// What a message proof needs up to the receipts root: an execution header in a finalized block or an ancestor of one.
#[derive(codec::Encode, serde::Serialize)]
pub struct MessageProof {
    pub header: Header,
    /// Branch in `block_roots` of the finalized block with this root. None if `header` is itself finalized.
    pub ancestry: Option<(Vec<H>, H)>,
    pub execution_header_rlp: Vec<u8>,
    pub execution_branch: Vec<H>,
    /// As the execution client reports it, for tests. Not part of the SCALE output.
    #[codec(skip)]
    pub receipts_root: String,
}
/// `signed_execution_payload_bid.message.parent_block_hash` in `BeaconBlockBody`.
const EXECUTION_BLOCK_HASH: u64 = 2856;

pub fn build(dir: &str, threshold: (u64, u64)) -> (Config, CoreSnapshot, Vec<Update>, Vec<MessageProof>) {
    let load = |p: String| -> Value { let p = format!("{dir}/{p}"); serde_json::from_slice::<Value>(&fs::read(&p).unwrap_or_else(|e| panic!("{p}: {e}"))).unwrap()["data"].take() };
    let spec = load("spec.json".into()); let preset = preset(&spec);
    let mut slots: Vec<u64> = fs::read_dir(format!("{dir}/states")).unwrap().filter_map(|e| e.unwrap().file_name().to_str()?.strip_suffix(".ssz")?.parse().ok()).collect();
    slots.sort();

    // Every state must hash to the state root in its block's header, which checks the whole schema.
    let mut states = BTreeMap::new();
    for slot in &slots {
        let h = load(format!("blocks/{slot}.header.json")); let head = header(&h["header"]["message"]);
        assert_eq!(head.root(), fixed(&h["root"]), "slot {slot}: block root");
        let st = State::new(&preset, fs::read(format!("{dir}/states/{slot}.ssz")).unwrap());
        assert_eq!(st.tree.root, head.state_root, "slot {slot}: state root"); assert_eq!(st.slot(), *slot);
        states.insert(*slot, (head, st));
    }
    println!("{} states match their blocks' state roots", states.len());
    let st = &states[&slots[0]].1;
    let cfg = chain_config(&spec, st, threshold);

    // A reorg within an epoch is only harmless if the next core and its committees are settled when the epoch starts.
    let mut next = BTreeMap::new();
    for (_, st) in states.values() {
        let e = st.slot() / cfg.slots_per_epoch + 1; let set = st.attesting_set(e); let members: Vec<Member> = set.core.iter().map(|i| st.member(*i)).collect();
        let new = (set, st.randao_mix(&cfg, e), members); assert_eq!(*next.entry(e).or_insert_with(|| new.clone()), new, "the next core changed within an epoch");
    }
    println!("next core is the same in all states of an epoch, in {} epochs", next.len());

    // Votes per slot and data: attester to signature. Blocks carry votes for earlier slots.
    let mut votes = BTreeMap::new();
    let duties = |epoch| states.values().find(|x| x.0.slot / cfg.slots_per_epoch == epoch).map(|(_, st)| {
        let set = st.attesting_set(epoch); (seed(epoch, &st.randao_mix(&cfg, epoch)), set.core.iter().chain(&set.orbit).copied().collect())
    });
    for slot in &slots { add_votes(&cfg, &load(format!("blocks/{slot}.json"))["message"], duties, &mut votes) }

    let first = slots[0].div_ceil(cfg.slots_per_epoch) * cfg.slots_per_epoch;
    let (head, st) = states.range(first..).next().map(|x| x.1).expect("no block at the start of an epoch");
    let snapshot = st.snapshot(&cfg, *head);
    let mut store = Store::new(&cfg, &snapshot).expect("snapshot");
    let mut updates = vec![];
    loop {
        let e = store.epoch;
        // The best-supported slot whose block is in the same epoch, so its state has the next set.
        let best = votes.range(e * cfg.slots_per_epoch..(e + 1) * cfg.slots_per_epoch).filter_map(|(slot, v)| {
            let (head, st) = states.values().find(|(h, _)| h.slot / cfg.slots_per_epoch == e && v.keys().any(|d| d.beacon_block_root == h.root()))?;
            let (c, share) = confirm(&cfg, &store, *head, *slot, v)?;
            Some((share, std::cmp::Reverse(*slot), c, st))
        }).max_by_key(|x| (x.0, x.1));
        let Some((share, slot, confirmation, st)) = best else { break };
        let finality = states.values().find(|(h, _)| h.root() == st.finalized_root()).map(|(h, f)| st.finality(*h, f.block_roots()));
        let update = Update { finality, next_core: Some(st.set_proof(&cfg, e + 1, &store.members)), confirmation };
        let on = store.on_duty(&cfg, slot.0).len(); let before = store.members.clone();
        let fin = store.apply(&cfg, &update).expect("own update");
        println!("epoch {e}: slot {} has {:.0}% of core stake, {on} core members on duty, {} signatures used; core for {}: {} joined, {} left, {} supplied; finalized slot {:?}", slot.0, share as f64 / 1e4,
            update.confirmation.votes.iter().map(|v| v.signatures.len()).sum::<usize>(), e + 1,
            store.members.iter().filter(|m| before.binary_search_by_key(&m.index, |b| b.index).is_err()).count(), before.iter().filter(|m| store.members.binary_search_by_key(&m.index, |b| b.index).is_err()).count(),
            update.next_core.as_ref().unwrap().members.len(), fin.map(|h| h.slot));
        updates.push(update);
    }

    // For each newly finalized block: a proof for that block, and one for the block before it.
    let mut messages = vec![];
    let mut done = snapshot.header.slot;
    for f in updates.iter().filter_map(|u| u.finality.as_ref()) {
        let (fin, st) = (f.finalized_header, &states[&f.finalized_header.slot].1);
        if fin.slot <= done { continue }
        done = fin.slot;
        for (slot, (head, _)) in states.range(..=fin.slot).rev().take(2) {
            let schema = signed_block(cfg.max_committees_per_slot as usize);
            let raw = fs::read(format!("{dir}/blocks/{slot}.ssz")).unwrap();
            let crate::ssz::T::Container(top) = &schema else { unreachable!() }; let message = &top[0].1;
            let crate::ssz::T::Container(block) = message else { unreachable!() };
            let body = block[4].1.tree(message.field(schema.field(&raw, "message"), "body"));
            assert_eq!(body.root, head.body_root, "slot {slot}: body root");
            let hash = hex::encode(body.at(EXECUTION_BLOCK_HASH).root.0);
            let Ok(reply) = fs::read(format!("{dir}/el/0x{hash}.json")) else { continue };
            let block: Value = serde_json::from_slice(&fs::read(format!("{dir}/el/0x{hash}.block.json")).unwrap()).unwrap();
            let n = cfg.slots_per_historical_root;
            let ancestry = (*slot != fin.slot).then(|| (st.tree.at(gindex::BLOCK_ROOTS).branch(n + slot % n), fin.root()));
            messages.push(MessageProof { header: *head, ancestry, execution_header_rlp: hx(&serde_json::from_slice::<Value>(&reply).unwrap()["result"]), execution_branch: body.branch(EXECUTION_BLOCK_HASH), receipts_root: block["result"]["receiptsRoot"].as_str().unwrap().into() });
        }
    }
    println!("{} message proofs", messages.len());
    (cfg, snapshot, updates, messages)
}
