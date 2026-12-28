import tempfile
import unittest
from pathlib import Path

from verify_stack import ELF, PHDR, PT_GNU_STACK, RW, verify


def image(*flags):
    ident = b"\x7fELF\x02\x01\x01"
    header = ELF.pack(ident, 3, 62, 1, 0, ELF.size, 0, 0, ELF.size, PHDR.size,
                      len(flags) + 1, 0, 0, 0)
    load = PHDR.pack(1, 5, 0, 0, 0, 0, 0, 4096)
    return header + load + b"".join(
        PHDR.pack(PT_GNU_STACK, flag, 0, 0, 0, 0, 0, 16) for flag in flags
    )


class StackTest(unittest.TestCase):
    def test_metadata(self):
        with tempfile.TemporaryDirectory() as folder:
            path = Path(folder) / "lib.so"
            path.write_bytes(image(RW))
            verify(path)
            for invalid in [image(), image(7), image(4), image(RW, RW), image(RW)[:-1], b""]:
                with self.subTest(invalid=invalid):
                    path.write_bytes(invalid)
                    with self.assertRaises(ValueError):
                        verify(path)

    def test_truncated_program_header(self):
        with tempfile.TemporaryDirectory() as folder:
            path = Path(folder) / "lib.so"
            path.write_bytes(image(RW)[:ELF.size + PHDR.size - 1])
            with self.assertRaisesRegex(ValueError, "^truncated program header table$"):
                verify(path)


if __name__ == "__main__":
    unittest.main()
