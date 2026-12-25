# 改了 esp32-pc.html 后运行：python make_header.py ，重新生成 esp32_pc_page.h
import gzip, pathlib
d = pathlib.Path(__file__).parent
z = gzip.compress((d / 'esp32-pc.html').read_bytes().replace(b'\r\n', b'\n'), 9, mtime=0)
rows = '\n'.join(','.join(f'0x{b:02x}' for b in z[i:i + 16]) + ',' for i in range(0, len(z), 16))
(d / 'esp32_pc_page.h').write_text(
    '// 由 esp32-pc.html 生成（gzip）：响应头需带  Content-Encoding: gzip  和  Content-Type: text/html; charset=utf-8\n'
    '#pragma once\n#include <stdint.h>\nstatic const uint8_t PC_PAGE_GZ[] __attribute__((aligned(4))) = {\n' + rows +
    f'\n}};\nstatic const unsigned int PC_PAGE_GZ_LEN = {len(z)};\n', encoding='utf-8', newline='\n')
print('gzip', len(z), 'bytes')
