//! The PQ `BeaconState` (consensus-specs `pq-orbit`, as in sigp/lighthouse@orb-devnet-0) and the proofs we take from it.
use crate::ssz::{Node, T, T::*};
use pq_light_client::*;

pub struct Preset { pub slots_per_epoch: usize, pub historical_root: usize, pub historical_vector: usize, pub slashings_vector: usize, pub ptc: usize }
fn u() -> T { Fixed(8) }
fn root() -> T { Fixed(32) }
fn key() -> T { Fixed(40) }
fn plist(t: T) -> T { Progressive(Box::new(t)) }
fn vector(t: T, n: usize) -> T { Vector(Box::new(t), n) }
fn checkpoint() -> T { Container(vec![("epoch", u()), ("root", root())]) }
pub fn attesting_set() -> T { Container(vec![("epoch", u()), ("core", plist(u())), ("orbit", plist(u())), ("orbit_candidate_count", u())]) }
pub fn validator() -> T {
    Container(vec![("pubkey", key()), ("vrf_root", key()), ("withdrawal_credentials", root()), ("effective_balance", u()), ("slashed", Fixed(1)),
        ("activation_eligibility_epoch", u()), ("activation_epoch", u()), ("exit_epoch", u()), ("withdrawable_epoch", u())])
}
fn bid() -> T {
    ProgressiveContainer(["parent_block_hash", "parent_block_root", "block_hash", "prev_randao", "fee_recipient", "gas_limit", "builder_index", "slot", "value",
        "execution_payment", "blob_kzg_commitments", "execution_requests_root"].into_iter().enumerate()
        .map(|(i, n)| (n, match i { 0..4 | 11 => root(), 4 => Fixed(20), 10 => plist(Fixed(48)), _ => u() }, i as u64)).collect())
}
/// `SignedBeaconBlock`. Slashings and execution requests are left without element types, so blocks that have any
/// are refused; the devnet's have none.
pub fn signed_block(max_committees: usize) -> T {
    let none = || plist(Fixed(usize::MAX));
    let data = Container(vec![("slot", u()), ("index", u()), ("beacon_block_root", root()), ("source", checkpoint()), ("target", checkpoint())]);
    let attestation = ProgressiveContainer(vec![("aggregation_bits", ProgressiveBitlist, 0), ("data", data, 1), ("signature", plist(Fixed(2264)), 2), ("committee_bits", Fixed(max_committees.div_ceil(8)), 3)]);
    let body = ProgressiveContainer(vec![("randao_reveal", vector(key(), 33), 0), ("graffiti", root(), 2), ("proposer_slashings", none(), 3), ("attester_slashings", none(), 4),
        ("attestations", plist(attestation), 5), ("signed_execution_payload_bid", Container(vec![("message", bid()), ("signature", Fixed(2264))]), 10),
        ("parent_execution_requests", ProgressiveContainer((0..10).map(|i| ("requests", none(), i)).collect()), 12)]);
    let block = Container(vec![("slot", u()), ("proposer_index", u()), ("parent_root", root()), ("state_root", root()), ("body", body)]);
    Container(vec![("message", block), ("signature", Fixed(2264))])
}
pub fn beacon_state(p: &Preset) -> T {
    let withdrawal = || Container(vec![("fee_recipient", Fixed(20)), ("amount", u()), ("builder_index", u())]);
    let fields = vec![
        ("genesis_time", u()), ("genesis_validators_root", root()), ("slot", u()),
        ("fork", Container(vec![("previous_version", Fixed(4)), ("current_version", Fixed(4)), ("epoch", u())])),
        ("latest_block_header", Container(vec![("slot", u()), ("proposer_index", u()), ("parent_root", root()), ("state_root", root()), ("body_root", root())])),
        ("block_roots", vector(root(), p.historical_root)), ("state_roots", vector(root(), p.historical_root)), ("historical_roots", List(Box::new(root()), 1 << 24)),
        ("validators", plist(validator())), ("balances", plist(u())),
        ("randao_mixes", vector(root(), p.historical_vector)), ("slashings", vector(u(), p.slashings_vector)),
        ("previous_epoch_participation", plist(Fixed(1))), ("current_epoch_participation", plist(Fixed(1))), ("justification_bits", Fixed(1)),
        ("previous_justified_checkpoint", checkpoint()), ("current_justified_checkpoint", checkpoint()), ("finalized_checkpoint", checkpoint()),
        ("inactivity_scores", plist(u())), ("latest_block_hash", root()), ("next_withdrawal_index", u()), ("next_withdrawal_validator_index", u()),
        ("historical_summaries", List(Box::new(Container(vec![("block_summary_root", root()), ("state_summary_root", root())])), 1 << 24)),
        ("deposit_balance_to_consume", u()), ("exit_balance_to_consume", u()), ("earliest_exit_epoch", u()), ("consolidation_balance_to_consume", u()), ("earliest_consolidation_epoch", u()),
        // Always empty so far, so the devnet doesn't test the element types of the next three.
        ("pending_deposits", plist(Container(vec![("pubkey", Fixed(48)), ("withdrawal_credentials", root()), ("amount", u()), ("signature", Fixed(96)), ("slot", u())]))),
        ("pending_partial_withdrawals", plist(Container(vec![("validator_index", u()), ("amount", u()), ("withdrawable_epoch", u())]))),
        ("pending_consolidations", plist(Container(vec![("source_index", u()), ("target_index", u())]))),
        ("proposer_lookahead", vector(u(), 2 * p.slots_per_epoch)),
        ("builders", plist(Container(vec![("pubkey", key()), ("version", Fixed(1)), ("execution_address", Fixed(20)), ("balance", u()), ("deposit_epoch", u()), ("withdrawable_epoch", u())]))),
        ("next_withdrawal_builder_index", u()), ("execution_payload_availability", Fixed(p.historical_root / 8)),
        ("builder_pending_payments", vector(Container(vec![("weight", u()), ("withdrawal", withdrawal()), ("proposer_index", u())]), 2 * p.slots_per_epoch)),
        ("builder_pending_withdrawals", plist(withdrawal())), ("latest_execution_payload_bid", bid()),
        ("payload_expected_withdrawals", plist(Container(vec![("index", u()), ("validator_index", u()), ("address", Fixed(20)), ("amount", u())]))),
        ("ptc_window", vector(vector(u(), p.ptc), 3 * p.slots_per_epoch)),
        ("validator_preregistrations", plist(Container(vec![("pubkey", key()), ("withdrawal_credentials", root()), ("vrf_root", key()), ("expiry_epoch", u())]))),
        ("builder_preregistrations", plist(Container(vec![("pubkey", key()), ("withdrawal_credentials", root()), ("expiry_epoch", u())]))),
        ("attesting_sets", vector(attesting_set(), 3)), ("core_entry_balance", u()),
    ];
    let positions = (0..53).filter(|i| ![8, 9, 10, 22, 23, 28, 46, 47, 50].contains(i));
    assert_eq!(fields.len(), positions.clone().count());
    ProgressiveContainer(fields.into_iter().zip(positions).map(|((n, t), i)| (n, t, i)).collect())
}

pub fn n8(b: &[u8]) -> u64 { u64::from_le_bytes(b[..8].try_into().unwrap()) }
fn bytes<const N: usize>(b: &[u8]) -> B<N> { B(b.try_into().unwrap()) }

pub struct State { schema: T, data: Vec<u8>, pub tree: Node }
impl State {
    pub fn new(p: &Preset, data: Vec<u8>) -> Self { let schema = beacon_state(p); let tree = schema.tree(&data); State { schema, data, tree } }
    pub fn field(&self, name: &str) -> &[u8] { self.schema.field(&self.data, name) }
    pub fn slot(&self) -> u64 { n8(self.field("slot")) }
    pub fn finalized_root(&self) -> H { bytes(&self.field("finalized_checkpoint")[8..]) }
    pub fn attesting_set(&self, epoch: u64) -> AttestingSet {
        let all = self.field("attesting_sets");
        let sets = Container(vec![("0", attesting_set()), ("1", attesting_set()), ("2", attesting_set())]);
        let f = attesting_set().fields(sets.fields(all)[epoch as usize % 3]);
        assert_eq!(n8(f[0]), epoch, "state has no attesting set for this epoch");
        let list = |b: &[u8]| b.chunks(8).map(|c| n8(c).try_into().expect("index over 32 bits")).collect();
        AttestingSet { epoch, core: list(f[1]), orbit: list(f[2]), orbit_candidate_count: n8(f[3]) }
    }
    pub fn member(&self, index: u32) -> Member {
        let t = validator(); let n = t.size().unwrap(); let v = &self.field("validators")[index as usize * n..][..n];
        Member { index, pubkey: bytes(t.field(v, "pubkey")), effective_balance: n8(t.field(v, "effective_balance")) }
    }
    pub fn randao_mix(&self, cfg: &Config, epoch: u64) -> H { self.tree.at(gindex::randao_mix(cfg, epoch)).root }
    /// The set of `epoch` with the members that differ from `held`.
    /// With `core_root` (EIP-8566) only this function and the client's `check_set` change.
    pub fn set_proof(&self, cfg: &Config, epoch: u64, held: &[Member]) -> SetProof {
        let attesting_set = self.attesting_set(epoch);
        let mut core = attesting_set.core.clone(); core.sort();
        let members = core.iter().map(|i| self.member(*i)).filter(|m| !held.contains(m)).collect();
        let proof = self.tree.multiproof(&gindex::set(cfg, epoch, core.into_iter()));
        SetProof { attesting_set, randao_mix: self.randao_mix(cfg, epoch), members, proof }
    }
    pub fn snapshot(&self, cfg: &Config, header: Header) -> CoreSnapshot {
        let (block_roots_root, block_roots_branch) = self.block_roots();
        CoreSnapshot { header, set: self.set_proof(cfg, header.slot / cfg.slots_per_epoch, &[]), block_roots_root, block_roots_branch }
    }
    pub fn block_roots(&self) -> (H, Vec<H>) { (self.tree.at(gindex::BLOCK_ROOTS).root, self.tree.branch(gindex::BLOCK_ROOTS)) }
    /// Proof of the finalized header, given `block_roots` of that block's own state.
    pub fn finality(&self, finalized_header: Header, (block_roots_root, block_roots_branch): (H, Vec<H>)) -> FinalityProof {
        assert_eq!(finalized_header.root(), self.finalized_root());
        FinalityProof { finalized_header, finality_branch: self.tree.branch(gindex::FINALIZED_ROOT), block_roots_root, block_roots_branch }
    }
}
