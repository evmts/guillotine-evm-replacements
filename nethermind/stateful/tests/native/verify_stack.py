"""Check Linux x86-64 DSO stack metadata after each BOLT transformation."""
from pathlib import Path
import struct
import sys

ELF = struct.Struct("<16sHHIQQQIHHHHHH")
PHDR = struct.Struct("<IIQQQQQQ")
PT_GNU_STACK = 0x6474E551
RW = 4 | 2


def verify(path):
    with path.open("rb") as f:
        header = f.read(ELF.size)
        if len(header) != ELF.size:
            raise ValueError("truncated ELF header")
        ident, kind, arch, _, _, offset, _, _, _, entry_size, count, *_ = ELF.unpack(header)
        if ident[:7] != b"\x7fELF\x02\x01\x01" or kind != 3 or arch != 62:
            raise ValueError("expected an x86-64 ELF shared object")
        if offset < ELF.size or entry_size != PHDR.size or not 0 < count < 65535:
            raise ValueError("invalid program header table")
        f.seek(offset)
        stack = []
        for _ in range(count):
            ph = f.read(PHDR.size)
            if len(ph) != PHDR.size:
                raise ValueError("truncated program header table")
            tag, flags, *_ = PHDR.unpack(ph)
            if tag == PT_GNU_STACK:
                stack.append(flags)
        if stack != [RW]:
            raise ValueError(f"expected one RW PT_GNU_STACK, found flags {stack}")


if __name__ == "__main__":
    if len(sys.argv) < 2:
        sys.exit("provide at least one library to verify")
    for arg in sys.argv[1:]:
        try:
            verify(Path(arg))
        except (OSError, ValueError) as error:
            sys.exit(f"{arg}: {error}")
