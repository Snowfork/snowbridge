//! What a PQ Orbit light client receives and how it checks it: the proof tool's output format and the rules the
//! BridgeHub pallet will apply. Follows EIP-8576's draft, except that there is no `core_root` yet, so core members
//! are proven against the validator registry. That difference is confined to `check_set`.
#![cfg_attr(not(feature = "std"), no_std)]
extern crate alloc;
use alloc::{vec, vec::Vec};
use codec::{Decode, DecodeWithMemTracking, Encode, MaxEncodedLen};
use scale_info::TypeInfo;
pub mod merkle;
/// Real devnet updates, epochs 20 to 27, for the tests of crates that use this one.
#[cfg(feature = "std")]
pub const FIXTURES: &str = concat!(env!("CARGO_MANIFEST_DIR"), "/../fixtures/small-core");
use merkle::*;

/// Fixed-size bytes, hex in JSON.
#[derive(Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Hash, Encode, Decode, DecodeWithMemTracking, TypeInfo, MaxEncodedLen, Debug)]
pub struct B<const N: usize>(pub [u8; N]);
impl<const N: usize> Default for B<N> { fn default() -> Self { B([0; N]) } }
pub type H = B<32>;
pub type PublicKey = B<{ slot_verify::PK }>;
pub type Signature = B<{ slot_verify::SIG }>;
#[cfg(feature = "std")]
impl<const N: usize> serde::Serialize for B<N> {
    fn serialize<S: serde::Serializer>(&self, s: S) -> Result<S::Ok, S::Error> { s.serialize_str(&format!("0x{}", hex::encode(self.0))) }
}

macro_rules! data { ($($(#[$m:meta])* struct $n:ident { $($(#[$f:meta])* $k:ident: $t:ty),* $(,)? })*) => { $(
    $(#[$m])* #[derive(Clone, PartialEq, Eq, Encode, Decode, DecodeWithMemTracking, TypeInfo, Debug)]
    #[cfg_attr(feature = "std", derive(serde::Serialize))]
    pub struct $n { $($(#[$f])* pub $k: $t),* }
)* } }
data! {
    #[derive(MaxEncodedLen)]
    struct Config {
        slots_per_epoch: u64,
        epochs_per_historical_vector: u64,
        /// Length of `block_roots`, for ancestry proofs.
        slots_per_historical_root: u64,
        shuffle_rounds: u8,
        max_committees_per_slot: u64,
        target_committee_size: u64,
        genesis_validators_root: H,
        fork_version: B<4>,
        /// Share of the core stake on duty in a slot that must have signed.
        threshold: (u64, u64),
    }
    #[derive(Copy)]
    struct Header { slot: u64, proposer_index: u64, parent_root: H, state_root: H, body_root: H }
    #[derive(Copy, PartialOrd, Ord)]
    struct Checkpoint { epoch: u64, root: H }
    #[derive(Copy, PartialOrd, Ord)]
    struct AttestationData { slot: u64, index: u64, beacon_block_root: H, source: Checkpoint, target: Checkpoint }
    /// `core` is in rank order, `orbit` sorted, as in the beacon state.
    struct AttestingSet { epoch: u64, core: Vec<u32>, orbit: Vec<u32>, orbit_candidate_count: u64 }
    #[derive(Copy, PartialOrd, Ord)]
    struct Member { index: u32, pubkey: PublicKey, effective_balance: u64 }
    /// The attesting set of one epoch, the RANDAO mix that seeds its committees, and its core members' keys and balances.
    struct SetProof {
        attesting_set: AttestingSet,
        randao_mix: H,
        /// Members the client doesn't hold yet with this key and balance, sorted by index. A snapshot has them all.
        members: Vec<Member>,
        /// One multiproof of all of the above, for every core member, against the state root.
        proof: Vec<H>,
    }
    /// Bootstrap from a trusted header.
    struct CoreSnapshot { header: Header, set: SetProof, block_roots_root: H, block_roots_branch: Vec<H> }
    /// Votes for one `AttestationData`. `participation` has one bit per core table entry, lowest bit first, and
    /// `signatures` one entry per set bit, in order.
    struct Votes { data: AttestationData, participation: Vec<u8>, signatures: Vec<Signature> }
    /// Core votes of one slot for `attested_header`.
    struct SlotConfirmation { attested_header: Header, votes: Vec<Votes> }
    struct FinalityProof {
        finalized_header: Header,
        finality_branch: Vec<H>,
        block_roots_root: H,
        /// Against `finalized_header.state_root`, for ancestry proofs as in the current client.
        block_roots_branch: Vec<H>,
    }
    /// One call: a confirmed block, and what its state proves.
    struct Update { confirmation: SlotConfirmation, finality: Option<FinalityProof>, next_core: Option<SetProof> }
}

impl Config {
    /// Rules out values that would divide by zero, break Merkle positions or accept any vote.
    pub fn is_valid(&self) -> bool {
        self.slots_per_epoch > 0 && self.max_committees_per_slot > 0 && self.target_committee_size > 0
            && self.epochs_per_historical_vector.is_power_of_two() && self.epochs_per_historical_vector > gindex::MIN_SEED_LOOKAHEAD
            && self.slots_per_historical_root.is_power_of_two() && self.threshold.0 > 0 && self.threshold.0 <= self.threshold.1
    }
}
/// Most `Votes` in a confirmation, as in EIP-8566.
pub const MAX_VOTE_GROUPS: usize = 4;

/// Generalized indices in the PQ `BeaconState`. The proof tool checks them against real states.
pub mod gindex {
    use super::*;
    pub const BLOCK_ROOTS: u64 = 352;
    pub const FINALIZED_ROOT: u64 = 735;
    const VALIDATORS: u64 = 358;
    const RANDAO_MIXES: u64 = 360;
    /// Position 51, as in the spec commit that orb-devnet-0 pins (`eda0e51e`). The `pq-orbit` branch has since
    /// moved it to 50, which is what EIP-8566 uses (2973).
    const ATTESTING_SETS: u64 = 2974;
    pub const MIN_SEED_LOOKAHEAD: u64 = 1;
    pub fn attesting_set(epoch: u64) -> u64 { ATTESTING_SETS * 4 + epoch % 3 }
    /// The mix that seeds the committees of `epoch`.
    pub fn randao_mix(cfg: &Config, epoch: u64) -> u64 {
        let n = cfg.epochs_per_historical_vector;
        RANDAO_MIXES * n.next_power_of_two() + (epoch % n + n - MIN_SEED_LOOKAHEAD - 1) % n
    }
    /// The key and effective balance leaves of a validator record.
    pub fn validator(index: u32) -> [u64; 2] {
        let g = progressive_gindex(2 * VALIDATORS, index as u64) * 16;
        [g, g + 3]
    }
    /// All leaves a `SetProof` covers, left to right.
    pub fn set(cfg: &Config, epoch: u64, core: impl Iterator<Item = u32>) -> Vec<u64> {
        core.flat_map(validator).chain([randao_mix(cfg, epoch), attesting_set(epoch)]).collect()
    }
}

fn list_u64(list: &[u32]) -> H {
    let chunks: Vec<H> = list.chunks(4).map(|c| {
        let mut x = [0; 32];
        for (i, v) in c.iter().enumerate() { x[8 * i..][..4].copy_from_slice(&v.to_le_bytes()) }
        B(x)
    }).collect();
    hash(&progressive(&chunks), &uint(list.len() as u64))
}
impl Header {
    pub fn root(&self) -> H { merkleize(vec![uint(self.slot), uint(self.proposer_index), self.parent_root, self.state_root, self.body_root], 3) }
}
impl Checkpoint { fn root(&self) -> H { hash(&uint(self.epoch), &self.root) } }
impl AttestationData {
    pub fn root(&self) -> H { merkleize(vec![uint(self.slot), uint(self.index), self.beacon_block_root, self.source.root(), self.target.root()], 3) }
    /// What attesters sign: domain `DOMAIN_BEACON_ATTESTER`, fork version and genesis validators root.
    pub fn signing_root(&self, cfg: &Config) -> H {
        let fork = hash(&chunk(&cfg.fork_version.0), &cfg.genesis_validators_root);
        let mut domain = [0; 32]; domain[0] = 1; domain[4..].copy_from_slice(&fork.0[..28]);
        hash(&self.root(), &B(domain))
    }
}
impl AttestingSet {
    pub fn root(&self) -> H { merkleize(vec![uint(self.epoch), list_u64(&self.core), list_u64(&self.orbit), uint(self.orbit_candidate_count)], 2) }
}
impl Member {
    fn leaves(&self) -> [(u64, H); 2] {
        let [k, b] = gindex::validator(self.index);
        [(k, hash(&chunk(&self.pubkey.0[..32]), &chunk(&self.pubkey.0[32..]))), (b, uint(self.effective_balance))]
    }
}
impl Votes { pub fn positions(&self) -> impl Iterator<Item = usize> { (0..self.participation.len() * 8).filter(|i| self.participation[i / 8] >> (i % 8) & 1 == 1) } }

#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum Error {
    /// The set is for another epoch than expected.
    WrongEpoch,
    /// A core member is neither held already nor supplied, or the supplied list has members that are unsorted,
    /// duplicate, not in the core, or already held. Updates are free, so padding must not be accepted.
    BadMembers,
    BadSetProof,
    BadFinalityProof,
    BadBlockRootsProof,
    /// The votes are for another slot, epoch or block.
    WrongVote,
    /// Set bits and signatures don't match up, a group is empty, or there are too many groups.
    BadParticipation,
    NotOnDuty,
    VotedTwice,
    BelowThreshold,
    BadSignature,
    Empty,
}
use Error::*;
fn ensure(ok: bool, e: Error) -> Result<(), Error> { if ok { Ok(()) } else { Err(e) } }

/// Committees of `slot`, each in the order that aggregation bits use.
pub fn committees(cfg: &Config, seed: &H, mut active: Vec<u32>, slot: u64) -> Vec<Vec<u32>> {
    active.sort_unstable();
    slot_verify::shuffle(&mut active, &seed.0, cfg.shuffle_rounds);
    let n = active.len() as u64;
    let per_slot = (n / cfg.slots_per_epoch / cfg.target_committee_size).clamp(1, cfg.max_committees_per_slot);
    let at = |i| (n * i / (per_slot * cfg.slots_per_epoch)) as usize;
    let first = slot % cfg.slots_per_epoch * per_slot;
    (first..first + per_slot).map(|i| active[at(i)..at(i + 1)].to_vec()).collect()
}

/// What the client holds: the core table of one epoch and what is needed to work out its committees.
#[derive(Clone, PartialEq, Eq, Encode, Decode, TypeInfo, Debug)]
pub struct Store {
    pub epoch: u64,
    /// Sorted by validator index.
    pub members: Vec<Member>,
    pub orbit: Vec<u32>,
    pub seed: H,
}

/// Checks a `SetProof` for `epoch` against a trusted state root. `held` are the members already known.
/// With `core_root` (EIP-8566) only this function and the tool's `set_proof` change.
fn check_set(cfg: &Config, epoch: u64, held: &[Member], set: &SetProof, state_root: &H) -> Result<Store, Error> {
    ensure(set.attesting_set.epoch == epoch, WrongEpoch)?;
    let mut core = set.attesting_set.core.clone();
    core.sort_unstable();
    ensure(!core.is_empty() && core.windows(2).all(|w| w[0] < w[1]), BadMembers)?;
    let mut new = set.members.iter().peekable();
    let mut members = Vec::with_capacity(core.len());
    for index in core {
        let old = held.binary_search_by_key(&index, |m| m.index).ok().map(|i| held[i]);
        let supplied = new.next_if(|m| m.index == index).copied();
        ensure(supplied.is_none() || supplied != old, BadMembers)?;
        members.push(supplied.or(old).ok_or(BadMembers)?);
    }
    ensure(new.next().is_none(), BadMembers)?;
    let mut leaves: Vec<_> = members.iter().flat_map(Member::leaves).collect();
    leaves.push((gindex::randao_mix(cfg, epoch), set.randao_mix));
    leaves.push((gindex::attesting_set(epoch), set.attesting_set.root()));
    ensure(multiproof_root(&leaves, &set.proof) == Some(*state_root), BadSetProof)?;
    Ok(Store { epoch, members, orbit: set.attesting_set.orbit.clone(), seed: seed(epoch, &set.randao_mix) })
}
/// Committee seed: sha256(DOMAIN_BEACON_ATTESTER, epoch, mix).
pub fn seed(epoch: u64, mix: &H) -> H {
    let mut b = [0; 44]; b[0] = 1; b[4..12].copy_from_slice(&epoch.to_le_bytes()); b[12..].copy_from_slice(&mix.0);
    B(sha256(&b))
}

impl Store {
    /// Bootstraps from a snapshot whose header the caller trusts.
    pub fn new(cfg: &Config, s: &CoreSnapshot) -> Result<Self, Error> {
        ensure(branch_root(s.block_roots_root, &s.block_roots_branch, gindex::BLOCK_ROOTS) == Some(s.header.state_root), BadBlockRootsProof)?;
        check_set(cfg, s.header.slot / cfg.slots_per_epoch, &[], &s.set, &s.header.state_root)
    }
    /// Positions in `members` of the core members on duty in `slot`.
    pub fn on_duty(&self, cfg: &Config, slot: u64) -> Vec<usize> {
        let active = self.members.iter().map(|m| m.index).chain(self.orbit.iter().copied()).collect();
        let mut on: Vec<_> = committees(cfg, &self.seed, active, slot).into_iter().flatten()
            .filter_map(|v| self.members.binary_search_by_key(&v, |m| m.index).ok()).collect();
        on.sort_unstable();
        on
    }
    /// The one-slot rule: enough of the core stake on duty in one slot signed for `attested_header`.
    /// Signatures come last, so every other fault is cheap to reject.
    pub fn verify_slot(&self, cfg: &Config, c: &SlotConfirmation) -> Result<(), Error> {
        let slot = c.votes.first().ok_or(Empty)?.data.slot;
        let block = c.attested_header.root();
        ensure(slot / cfg.slots_per_epoch == self.epoch && c.attested_header.slot <= slot, WrongVote)?;
        let on_duty = self.on_duty(cfg, slot);
        let stake = |p: &mut dyn Iterator<Item = usize>| p.map(|i| self.members[i].effective_balance as u128).sum::<u128>();
        ensure(c.votes.len() <= MAX_VOTE_GROUPS, BadParticipation)?;
        let mut signed = Vec::new();
        for v in &c.votes {
            ensure(v.data.slot == slot && v.data.beacon_block_root == block && v.data.target.epoch == self.epoch, WrongVote)?;
            ensure(v.participation.len() == self.members.len().div_ceil(8), BadParticipation)?;
            let before = signed.len();
            signed.extend(v.positions());
            ensure(signed.len() > before && signed.len() - before == v.signatures.len(), BadParticipation)?;
        }
        ensure(signed.iter().all(|p| on_duty.binary_search(p).is_ok()), NotOnDuty)?;
        let mut unique = signed.clone(); unique.sort_unstable(); unique.dedup();
        ensure(unique.len() == signed.len(), VotedTwice)?;
        let (weight, total) = (stake(&mut signed.into_iter()), stake(&mut on_duty.into_iter()));
        ensure(weight > 0 && weight * cfg.threshold.1 as u128 >= total * cfg.threshold.0 as u128, BelowThreshold)?;
        for v in &c.votes {
            let message = v.data.signing_root(cfg);
            for (p, s) in v.positions().zip(&v.signatures) {
                ensure(slot_verify::verify_vote(&self.members[p].pubkey.0, &message.0, &s.0), BadSignature)?;
            }
        }
        Ok(())
    }
    /// Applies an update. Returns the finalized header it proves, if any. On error nothing changes.
    pub fn apply(&mut self, cfg: &Config, u: &Update) -> Result<Option<Header>, Error> {
        ensure(u.finality.is_some() || u.next_core.is_some(), Empty)?;
        self.verify_slot(cfg, &u.confirmation)?;
        let attested = &u.confirmation.attested_header;
        if let Some(f) = &u.finality {
            let root = f.finalized_header.root();
            ensure(branch_root(root, &f.finality_branch, gindex::FINALIZED_ROOT) == Some(attested.state_root), BadFinalityProof)?;
            ensure(branch_root(f.block_roots_root, &f.block_roots_branch, gindex::BLOCK_ROOTS) == Some(f.finalized_header.state_root), BadBlockRootsProof)?;
        }
        if let Some(set) = &u.next_core {
            // Only a block of this epoch has the final mix and attesting set of the next.
            ensure(attested.slot / cfg.slots_per_epoch == self.epoch, WrongEpoch)?;
            *self = check_set(cfg, self.epoch + 1, &self.members, set, &attested.state_root)?;
        }
        Ok(u.finality.as_ref().map(|f| f.finalized_header))
    }
}
