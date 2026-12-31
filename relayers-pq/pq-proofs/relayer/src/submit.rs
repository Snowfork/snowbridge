//! Sends BridgeHub the saved update for the epoch it is at.
use crate::{beacon::Res, build::{latest_store, read}, log};
use codec::{Compact, Decode, DecodeAll, Encode};
use pq_light_client::*;
use sp_crypto_hashing::twox_128;
use std::{io::Write, time::{Duration, Instant, SystemTime, UNIX_EPOCH}};
use subxt::{Metadata, OnlineClient, PolkadotConfig, tx::{Payload, TxStatus}};
use subxt_signer::sr25519::Keypair;

pub const PALLET: &str = "EthereumBeaconClientPq";
pub fn key(item: &str, map_key: &[u8]) -> Vec<u8> { [&twox_128(PALLET.as_bytes())[..], &twox_128(item.as_bytes()), map_key].concat() }

/// `submit(update)`, already SCALE-encoded.
struct Submit(Vec<u8>);
impl Payload for Submit {
    fn encode_call_data_to(&self, metadata: &Metadata, out: &mut Vec<u8>) -> Result<(), subxt::ext::subxt_core::Error> {
        let pallet = metadata.pallet_by_name_err(PALLET)?;
        let call = pallet.call_variant_by_name("submit").ok_or_else(|| subxt::error::MetadataError::CallNameNotFound("submit".into()))?;
        out.extend([pallet.index(), call.index]); out.extend(&self.0); Ok(())
    }
}

struct Chain { api: OnlineClient<PolkadotConfig>, signer: Keypair }
impl Chain {
    async fn get<X: DecodeAll>(&self, key: Vec<u8>) -> Res<Option<X>> {
        Ok(match self.api.storage().at_latest().await?.fetch_raw(key).await? { Some(b) => Some(X::decode_all(&mut &b[..])?), None => None })
    }
    async fn core(&self) -> Res<Store> { self.get(key("CurrentCore", &[])).await?.ok_or("the client has no checkpoint".into()) }
    async fn finalized_slot(&self) -> Res<u64> {
        let root: [u8; 32] = self.get(key("LatestFinalizedBlockRoot", &[])).await?.ok_or("no finalized block")?;
        let (slot, _): (Compact<u64>, [u8; 32]) = self.get(key("FinalizedBeaconState", &root)).await?.ok_or("no finalized state")?;
        Ok(slot.0)
    }
    async fn balance(&self) -> Res<u128> {
        let id = self.signer.public_key().0;
        let k = [&twox_128(b"System")[..], &twox_128(b"Account"), &sp_crypto_hashing::blake2_128(&id), &id].concat();
        // nonce, consumers, providers, sufficients, then the free balance
        Ok(match self.api.storage().at_latest().await?.fetch_raw(k).await? { Some(b) => <(u32, u32, u32, u32, u128)>::decode(&mut &b[..])?.4, None => 0 })
    }
    /// Returns a record of the submission once it is in a block and has succeeded.
    async fn submit(&self, update: &Update) -> Res<serde_json::Value> {
        let (before, start) = (self.balance().await?, Instant::now());
        let tx = self.api.tx().create_signed(&Submit(update.encode()), &self.signer, Default::default()).await?;
        let length = tx.encoded().len();
        let mut progress = tx.submit_and_watch().await?;
        let block = loop {
            match progress.next().await.ok_or("transaction stream ended")?? {
                TxStatus::InBestBlock(b) | TxStatus::InFinalizedBlock(b) => break b,
                TxStatus::Error { message } | TxStatus::Invalid { message } | TxStatus::Dropped { message } => return Err(message.into()),
                _ => {}
            }
        };
        let events = block.wait_for_success().await?;
        let mut weight = (Compact(0u64), Compact(0u64), 0u8, 0u8);
        for e in events.iter() { let e = e?; if (e.pallet_name(), e.variant_name()) == ("System", "ExtrinsicSuccess") { weight = Decode::decode(&mut e.field_bytes())? } }
        let number = self.api.blocks().at(block.block_hash()).await?.number();
        Ok(serde_json::json!({ "block": number, "tx_bytes": length, "ref_time_ms": weight.0.0 as f64 / 1e9, "proof_size": weight.1.0,
            "signatures": update.confirmation.votes.iter().map(|v| v.signatures.len()).sum::<usize>(), "members_supplied": update.next_core.as_ref().map_or(0, |c| c.members.len()),
            "pays_no_fee": weight.3 == 1, "paid": before.saturating_sub(self.balance().await?) as u64, "inclusion_ms": start.elapsed().as_millis() as u64 }))
    }
}

pub async fn run(node: &str, dir: &str, signer: Keypair) -> Res<()> {
    let mut failures = 0;
    loop {
        // Reconnects after any error, so BridgeHub can go away and come back.
        let e = match follow(node, dir, &signer, &mut failures).await { Ok(()) => return Ok(()), Err(e) => e };
        failures += 1; log(&format!("submitter: {e}"));
        if failures >= 100 { return Err("giving up after 100 failures in a row".into()) }
        tokio::time::sleep(Duration::from_secs(6)).await;
    }
}
async fn follow(node: &str, dir: &str, signer: &Keypair, failures: &mut u32) -> Res<()> {
    let chain = Chain { api: OnlineClient::from_insecure_url(node).await?, signer: signer.clone() };
    loop {
        let core = chain.core().await?;
        let ours: Option<Store> = read(dir, &format!("store-{}", core.epoch))?;
        if ours.as_ref().is_some_and(|s| *s != core) { return Err(format!("epoch {}: BridgeHub's core table differs from ours", core.epoch).into()) }
        let Some(update) = read::<Update>(dir, &format!("update-{}", core.epoch))? else {
            if ours.is_none() && latest_store(dir)?.is_some_and(|e| e > core.epoch) { return Err(format!("BridgeHub is at epoch {}, before our first saved update", core.epoch).into()) }
            tokio::time::sleep(Duration::from_secs(1)).await; continue
        };
        let mut r = chain.submit(&update).await?;
        *failures = 0;
        r["epoch"] = core.epoch.into(); r["attested_slot"] = update.confirmation.attested_header.slot.into(); r["finalized_slot"] = chain.finalized_slot().await?.into();
        r["time"] = SystemTime::now().duration_since(UNIX_EPOCH)?.as_secs().into();
        writeln!(std::fs::OpenOptions::new().create(true).append(true).open(format!("{dir}/submitted.jsonl"))?, "{r}")?;
        log(&format!("epoch {}: accepted in block {}, finalized slot {}, {} signatures, {} bytes, paid {}", core.epoch, r["block"], r["finalized_slot"], r["signatures"], r["tx_bytes"], r["paid"]));
    }
}

/// Puts the checkpoint in a raw chain spec, as `force_checkpoint` would store it: a local BridgeHub has no root account.
pub fn add_checkpoint(spec: &mut serde_json::Value, cfg: &Config, snapshot: &CoreSnapshot) -> Res<()> {
    let core = Store::new(cfg, snapshot).map_err(|e| format!("{e:?}"))?; let root = snapshot.header.root().0;
    let top = spec["genesis"]["raw"]["top"].as_object_mut().ok_or("not a raw chain spec")?;
    for (k, v) in [(key("ChainConfig", &[]), cfg.encode()), (key("CurrentCore", &[]), core.encode()), (key("InitialCheckpointRoot", &[]), root.encode()), (key("LatestFinalizedBlockRoot", &[]), root.encode()),
        (key("FinalizedBeaconState", &root), (Compact(snapshot.header.slot), snapshot.block_roots_root.0).encode()),
        (key("FinalizedBeaconStateIndex", &[]), 1u32.encode()), (key("FinalizedBeaconStateMapping", &1u32.encode()), root.encode())] {
        top.insert(format!("0x{}", hex::encode(k)), format!("0x{}", hex::encode(v)).into());
    }
    Ok(())
}
