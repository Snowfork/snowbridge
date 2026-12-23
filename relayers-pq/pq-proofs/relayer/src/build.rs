//! Follows the beacon chain and saves one update per epoch, as soon as one slot of the epoch passes the vote rule.
//! It doesn't wait for BridgeHub: states are only available for a few epochs, but a saved update stays valid.
//! Files in the work folder: `config`, `store-<epoch>` (the client's core table for that epoch), `update-<epoch>`
//! (moves it to the next epoch), `roots-<block root>` (`block_roots` proof of an epoch's first block).
use crate::{beacon::{Beacon, Res}, log};
use codec::{DecodeAll, Encode};
use pq_light_client::*;
use pq_proofs::{capture::{add_votes, chain_config, preset}, confirm, state::Preset};
use std::{collections::BTreeMap, fs, thread::sleep, time::Duration};

pub fn read<X: DecodeAll>(dir: &str, name: &str) -> Res<Option<X>> {
    match fs::read(format!("{dir}/{name}.scale")) {
        Ok(b) => Ok(Some(X::decode_all(&mut &b[..])?)),
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(None),
        Err(e) => Err(e.into()),
    }
}
/// Renames into place, so a reader never sees half a file.
pub fn write(dir: &str, name: &str, x: &impl Encode) -> Res<()> {
    fs::write(format!("{dir}/{name}.tmp"), x.encode())?;
    Ok(fs::rename(format!("{dir}/{name}.tmp"), format!("{dir}/{name}.scale"))?)
}
/// The latest epoch with a saved core table.
pub fn latest_store(dir: &str) -> Res<Option<u64>> {
    Ok(fs::read_dir(dir)?.filter_map(|f| f.ok()?.file_name().to_str()?.strip_prefix("store-")?.strip_suffix(".scale")?.parse().ok()).max())
}

/// Takes a snapshot at the finalized block, waiting for one that is the first block of its epoch: the states of
/// the rest of that epoch are then still available.
pub fn checkpoint(beacon: &Beacon, dir: &str, threshold: (u64, u64)) -> Res<(Config, CoreSnapshot)> {
    fs::create_dir_all(dir)?;
    if latest_store(dir)?.is_some() { return Err(format!("{dir} already has a client's files; use a new folder").into()) }
    let spec = beacon.spec()?; let preset = preset(&spec);
    loop {
        if beacon.finalized_epoch()? > 0
            && let Some(h) = beacon.header("finalized")?.filter(|h| h.slot % preset.slots_per_epoch as u64 == 0)
            && let Some(st) = beacon.state(&preset, &h)? {
            let cfg = chain_config(&spec, &st, threshold); let snapshot = st.snapshot(&cfg, h);
            let store = Store::new(&cfg, &snapshot).map_err(|e| format!("own snapshot: {e:?}"))?;
            write(dir, "config", &cfg)?; write(dir, "snapshot", &snapshot)?; write(dir, &format!("store-{}", store.epoch), &store)?;
            return Ok((cfg, snapshot))
        }
        log("waiting for a finalized block at the start of an epoch"); sleep(Duration::from_secs(6));
    }
}

/// Sets up a work folder from the files `pq-proofs` writes.
pub fn import(from: &str, dir: &str) -> Res<(Config, CoreSnapshot)> {
    fs::create_dir_all(dir)?;
    let get = |n: &str| format!("no {n} in {from}");
    let cfg: Config = read(from, "config")?.ok_or(get("config"))?; let snapshot: CoreSnapshot = read(from, "snapshot")?.ok_or(get("snapshot"))?;
    let mut store = Store::new(&cfg, &snapshot).map_err(|e| format!("snapshot: {e:?}"))?;
    write(dir, "config", &cfg)?; write(dir, &format!("store-{}", store.epoch), &store)?;
    while let Some(u) = read::<Update>(from, &format!("update-{:08}", store.epoch))? {
        let epoch = store.epoch; store.apply(&cfg, &u).map_err(|e| format!("epoch {epoch}: {e:?}"))?;
        write(dir, &format!("update-{epoch}"), &u)?; write(dir, &format!("store-{}", store.epoch), &store)?;
    }
    Ok((cfg, snapshot))
}

type RootsProof = (Header, H, Vec<H>);
/// `block_roots` proof of a finalized block, or of one that may become finalized. None if its state is gone.
fn roots_proof(beacon: &Beacon, preset: &Preset, dir: &str, root: &H) -> Res<Option<RootsProof>> {
    let name = format!("roots-{}", hex::encode(root.0));
    if let Some(p) = read(dir, &name)? { return Ok(Some(p)) }
    let Some(h) = beacon.header(&format!("0x{}", hex::encode(root.0)))? else { return Ok(None) };
    let Some(st) = beacon.state(preset, &h)? else { return Ok(None) };
    let (r, branch) = st.block_roots(); let p = (h, r, branch);
    write(dir, &name, &p)?; Ok(Some(p))
}

/// Builds the update of `store`'s epoch, waiting for its blocks.
fn build(beacon: &Beacon, preset: &Preset, cfg: &Config, dir: &str, store: &Store) -> Res<Update> {
    let spe = cfg.slots_per_epoch; let (epoch, start) = (store.epoch, store.epoch * spe);
    let duties = |e| (e == epoch).then(|| (store.seed, store.members.iter().map(|m| m.index).chain(store.orbit.iter().copied()).collect()));
    let (mut blocks, mut votes) = (BTreeMap::<H, Header>::new(), BTreeMap::new());
    // Blocks of the next epoch can still carry this epoch's votes.
    for slot in start..start + 2 * spe {
        while beacon.header("head")?.is_none_or(|h| h.slot < slot) { sleep(Duration::from_millis(500)) }
        let Some(h) = beacon.header(&slot.to_string())? else { continue };
        let root = h.root();
        let block = beacon.block(&root)?.ok_or("block vanished")?;
        // This epoch's checkpoint block may be finalized in two epochs, when its state may be gone.
        if blocks.is_empty() && slot < start + spe {
            let cp = if slot == start { root } else { h.parent_root };
            if roots_proof(beacon, preset, dir, &cp)?.is_none() { log(&format!("epoch {epoch}: no state for its checkpoint block")) }
        }
        if slot < start + spe { blocks.insert(root, h); }
        add_votes(cfg, &block, duties, &mut votes);
        for (s, v) in &votes {
            for head in v.keys().filter_map(|d| blocks.get(&d.beacon_block_root)) {
                let Some((confirmation, share)) = confirm(cfg, store, *head, *s, v) else { continue };
                let Some(st) = beacon.state(preset, head)? else { return Err(format!("epoch {epoch}: no node still has the state of slot {}; use an archive node, or a new checkpoint", head.slot).into()) };
                let finality = roots_proof(beacon, preset, dir, &st.finalized_root())?.map(|(h, r, b)| st.finality(h, (r, b)));
                if finality.is_none() { log(&format!("epoch {epoch}: no state for the finalized block, sending the next core only")) }
                log(&format!("epoch {epoch}: slot {s} has {:.0}% of its core stake, seen at slot {slot}", share as f64 / 1e4));
                return Ok(Update { confirmation, finality, next_core: Some(st.set_proof(cfg, epoch + 1, &store.members)) })
            }
        }
    }
    Err(format!("epoch {epoch}: no slot passes the vote rule, so the client can't follow; it needs a new checkpoint").into())
}

pub fn run(beacon: &Beacon, dir: &str) -> Res<()> {
    let cfg: Config = read(dir, "config")?.ok_or("no checkpoint in the work folder")?;
    let preset = preset(&beacon.spec()?);
    let mut store: Store = read(dir, &format!("store-{}", latest_store(dir)?.ok_or("no core table in the work folder")?))?.unwrap();
    loop {
        let epoch = store.epoch;
        let update = build(beacon, &preset, &cfg, dir, &store)?;
        // The same check the pallet makes, so we never send an update that fails.
        store.apply(&cfg, &update).map_err(|e| format!("epoch {epoch}: own update: {e:?}"))?;
        write(dir, &format!("update-{epoch}"), &update)?;
        write(dir, &format!("store-{}", store.epoch), &store)?;
    }
}
