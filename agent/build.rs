// Compiles the shared protobuf contracts in ../proto with a vendored protoc,
// so building the agent needs no system-wide protobuf installation.
fn main() -> Result<(), Box<dyn std::error::Error>> {
    let protoc = protoc_bin_vendored::protoc_bin_path()?;
    // SAFETY: build scripts are single-threaded at this point.
    unsafe { std::env::set_var("PROTOC", protoc) };
    let well_known = protoc_bin_vendored::include_path()?;

    let proto_root = std::path::Path::new("..");
    let agent_proto = proto_root.join("proto/remotecontroller/v1/agent.proto");
    let common_proto = proto_root.join("proto/remotecontroller/v1/common.proto");
    println!("cargo:rerun-if-changed={}", agent_proto.display());
    println!("cargo:rerun-if-changed={}", common_proto.display());

    tonic_prost_build::configure()
        // The server half is only used by the in-process test control plane.
        .build_server(true)
        .compile_protos(&[agent_proto], &[proto_root.to_path_buf(), well_known])?;
    Ok(())
}
