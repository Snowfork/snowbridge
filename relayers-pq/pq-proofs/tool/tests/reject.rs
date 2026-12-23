//! Replays real small-core devnet updates (`fixtures/small-core`, made by `pq-proofs build`), then checks that every
//! kind of tampering is refused, for the right reason, and leaves the client unchanged.
use codec::DecodeAll;
use pq_light_client::{Error::*, *};

fn read<X: DecodeAll>(name: &str) -> X {
    let p = format!("{}/../fixtures/small-core/{name}.scale", env!("CARGO_MANIFEST_DIR"));
    X::decode_all(&mut &std::fs::read(&p).expect(&p)[..]).unwrap()
}
/// The client at epoch 22 and that epoch's update, which has a finality proof and a core change.
fn ready() -> (Config, Store, Update) {
    let cfg: Config = read("config"); let mut store = Store::new(&cfg, &read("snapshot")).unwrap();
    for e in 20..22 { assert_eq!(store.apply(&cfg, &read(&format!("update-{e:08}"))), Ok(None)); assert_eq!(store.epoch, e + 1) }
    (cfg, store, read("update-00000022"))
}
fn rejects(want: Error, change: impl FnOnce(&mut Update, &Store, &Config)) {
    let (cfg, mut store, mut u) = ready(); let before = store.clone();
    change(&mut u, &store, &cfg);
    assert_eq!(store.apply(&cfg, &u), Err(want)); assert_eq!(store, before);
}
fn flip(u: &mut Update, p: usize) { u.confirmation.votes[0].participation[p / 8] ^= 1 << (p % 8) }

#[test]
fn accepts_real_updates() {
    let (cfg, mut store, u) = ready();
    assert_eq!(store.apply(&cfg, &u).unwrap().unwrap().slot, 160); assert_eq!(store.epoch, 23);
    assert_eq!(store.apply(&cfg, &u), Err(WrongVote), "replay");
}
#[test]
fn either_half_works_alone() {
    let (cfg, mut store, mut u) = ready(); let next = u.next_core.take();
    assert_eq!(store.apply(&cfg, &u).unwrap().unwrap().slot, 160); assert_eq!(store.epoch, 22);
    u.finality = None; assert_eq!(store.apply(&cfg, &u), Err(Empty));
    u.next_core = next; assert_eq!(store.apply(&cfg, &u), Ok(None)); assert_eq!(store.epoch, 23);
}
#[test]
fn votes() {
    for byte in [0, 4, 24, 1624, slot_verify::SIG - 1] { rejects(BadSignature, |u, _, _| u.confirmation.votes[0].signatures[1].0[byte] ^= 1) }
    rejects(BadSignature, |u, _, _| u.confirmation.votes[0].signatures.swap(0, 1));
    rejects(BadSignature, |u, _, _| u.confirmation.votes[0].data.source.root.0[0] ^= 1);
    rejects(BelowThreshold, |u, _, _| { let p = u.confirmation.votes[0].positions().next().unwrap(); flip(u, p); u.confirmation.votes[0].signatures.remove(0); });
    rejects(BadParticipation, |u, _, _| { u.confirmation.votes[0].signatures.pop(); });
    rejects(BadParticipation, |u, _, _| u.confirmation.votes[0].participation.push(0));
    rejects(VotedTwice, |u, _, _| { let v = u.confirmation.votes[0].clone(); u.confirmation.votes.push(v) });
    rejects(NotOnDuty, |u, s, c| {
        let on = s.on_duty(c, u.confirmation.votes[0].data.slot); let off = (0..s.members.len()).rfind(|p| !on.contains(p)).unwrap();
        flip(u, off); let v = &mut u.confirmation.votes[0]; let at = v.positions().position(|p| p == off).unwrap(); let sig = v.signatures[0]; v.signatures.insert(at, sig);
    });
    rejects(WrongVote, |u, _, _| u.confirmation.attested_header.state_root.0[0] ^= 1);
    rejects(WrongVote, |u, _, _| u.confirmation.votes[0].data.slot -= 8);
    rejects(WrongVote, |u, _, _| u.confirmation.votes[0].data.target.epoch += 1);
    rejects(Empty, |u, _, _| u.confirmation.votes.clear());
    // Padding: an empty group, or too many groups.
    rejects(BadParticipation, |u, _, _| { let mut v = u.confirmation.votes[0].clone(); v.signatures.clear(); v.participation.fill(0); u.confirmation.votes.push(v) });
    rejects(BadParticipation, |u, _, _| { let v = u.confirmation.votes[0].clone(); u.confirmation.votes.resize(MAX_VOTE_GROUPS + 1, v) });
}
#[test]
fn finality() {
    rejects(BadFinalityProof, |u, _, _| u.finality.as_mut().unwrap().finalized_header.state_root.0[0] ^= 1);
    rejects(BadFinalityProof, |u, _, _| { u.finality.as_mut().unwrap().finality_branch.pop(); });
    rejects(BadBlockRootsProof, |u, _, _| u.finality.as_mut().unwrap().block_roots_root.0[0] ^= 1);
}
#[test]
fn core_set() {
    fn set(u: &mut Update) -> &mut SetProof { u.next_core.as_mut().unwrap() }
    rejects(BadSetProof, |u, _, _| set(u).members[0].effective_balance *= 2);
    rejects(BadSetProof, |u, _, _| set(u).members[0].pubkey.0[39] ^= 1);
    rejects(BadSetProof, |u, _, _| set(u).randao_mix.0[0] ^= 1);
    rejects(BadSetProof, |u, _, _| set(u).attesting_set.core.swap(0, 1));
    rejects(BadSetProof, |u, _, _| set(u).attesting_set.orbit[0] += 1);
    rejects(BadSetProof, |u, _, _| { set(u).proof.pop(); });
    rejects(BadSetProof, |u, _, _| set(u).proof.push(H::default()));
    // A member the client holds, but supplied again with another balance.
    rejects(BadSetProof, |u, s, _| { let mut m = s.members[..].iter().find(|m| set(u).attesting_set.core.contains(&m.index)).copied().unwrap(); m.effective_balance += 1; set(u).members.push(m); set(u).members.sort() });
    // Padding: a member the client holds, supplied again unchanged.
    rejects(BadMembers, |u, s, _| { let m = s.members.iter().find(|m| set(u).attesting_set.core.contains(&m.index)).copied().unwrap(); set(u).members.push(m); set(u).members.sort() });
    rejects(BadMembers, |u, _, _| { set(u).members.pop(); });
    rejects(BadMembers, |u, _, _| { let m = set(u).members[0]; set(u).members.push(m) });
    rejects(BadMembers, |u, _, _| { let c = set(u).attesting_set.core[0]; set(u).attesting_set.core[1] = c });
    rejects(WrongEpoch, |u, _, _| set(u).attesting_set.epoch += 3);
}
#[test]
fn snapshot() {
    let cfg: Config = read("config"); let good: CoreSnapshot = read("snapshot");
    let mut s = good.clone(); s.set.members[3].effective_balance += 1; assert_eq!(Store::new(&cfg, &s), Err(BadSetProof));
    let mut s = good.clone(); s.set.members.remove(3); assert_eq!(Store::new(&cfg, &s), Err(BadMembers));
    let mut s = good; s.block_roots_root.0[0] ^= 1; assert_eq!(Store::new(&cfg, &s), Err(BadBlockRootsProof));
}
