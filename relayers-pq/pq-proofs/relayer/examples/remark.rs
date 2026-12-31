//! Control for block timings: sends a `System.remark` of a given size. Usage: remark <ws url> <bytes>
use subxt::{OnlineClient, PolkadotConfig, dynamic::{Value, tx}};
#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error + Send + Sync>> {
    let a: Vec<String> = std::env::args().collect(); let api = OnlineClient::<PolkadotConfig>::from_insecure_url(&a[1]).await?;
    let bytes: Vec<u8> = (0..a[2].parse::<usize>()?).map(|i| (i * 7919 >> 3) as u8).collect();
    let events = api.tx().sign_and_submit_then_watch_default(&tx("System", "remark", vec![Value::from_bytes(bytes)]), &subxt_signer::sr25519::dev::alice()).await?.wait_for_finalized_success().await?;
    println!("remark in a block, {} events", events.iter().count()); Ok(())
}
