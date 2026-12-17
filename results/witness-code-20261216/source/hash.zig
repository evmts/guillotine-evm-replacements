const k=@import("keccak_fast.zig");
threadlocal var active:bool=false;
threadlocal var count:u64=0;
pub export fn start103(mode:c_int)callconv(.c)void{
    if(active or mode!=3)@panic("unexpected hash mode");
    count=0;active=true;
}
pub export fn keccak103(data:[*]const u8,n:usize,out:*[32]u8)callconv(.c)void{
    if(!active)@panic("hash outside preparation");
    k.keccak256Bytes(data[0..n],out);
    count+=1;
}
pub export fn end103stats(out:*[5]u64)callconv(.c)void{
    if(!active)@panic("end outside block");
    out.*=.{count,0,0,0,0};
    active=false;
}
