---
description: "当需要读、写、改 Excel（.xlsx）时用：提取表格数据、生成工作簿、改单元格与公式、加图表。"
metadata:
  tools: "shell, read, write"
---

# Excel 处理

用 openpyxl。先分清要的是「值」还是「公式」，这决定 load_workbook 的参数，选错了改完会丢东西。

## 0. 环境（office 技能共用一个 venv）

    PY=.copher/office-venv/bin/python
    [ -x "$PY" ] || python3 -m venv .copher/office-venv
    "$PY" -c "import openpyxl" 2>/dev/null || "$PY" -m pip install -q openpyxl \
      || "$PY" -m pip install -q openpyxl -i https://pypi.tuna.tsinghua.edu.cn/simple

venv 建在工作区 .copher/ 下，之后所有脚本都用 "$PY" 跑。脚本超过一屏时先用 write 落成 .copher/office-work/xxx.py 再执行。没有 python3 时停下告诉用户装 Python 3。

## 1. 读取

    "$PY" - <<'EOF'
    from openpyxl import load_workbook
    wb = load_workbook("账目.xlsx", data_only=True, read_only=True)
    for ws in wb:
        print(f"== {ws.title} ({ws.max_row}x{ws.max_column})")
        for row in ws.iter_rows(max_row=min(ws.max_row, 30), values_only=True):
            print(row)
    EOF

- data_only=True 取公式的缓存计算结果；文件从没被 Excel/WPS 打开计算过时缓存是 None——这时改用 data_only=False 读公式本身，并告诉用户值需要重算。
- 大表用 read_only=True + iter_rows 流式读，先报行列规模再取样，不要全量打印。

## 2. 创建

    "$PY" - <<'EOF'
    from openpyxl import Workbook
    from openpyxl.styles import Font, PatternFill
    wb = Workbook()
    ws = wb.active
    ws.title = "汇总"
    ws.append(["项目", "金额", "占比"])
    for c in ws[1]:
        c.font = Font(bold=True)
        c.fill = PatternFill("solid", fgColor="DDEBF7")
    ws.append(["差旅", 1200, "=B2/SUM(B2:B4)"])
    ws.column_dimensions["A"].width = 18
    ws.freeze_panes = "A2"
    ws.auto_filter.ref = ws.dimensions
    wb.save("账目.xlsx")
    EOF

数字格式：cell.number_format = '#,##0.00' / '0.0%' / 'yyyy-mm-dd'。日期直接写 datetime 对象。

## 3. 编辑

- 改值保公式：load_workbook(path)（默认 data_only=False），改完 save。
- 千万别用 data_only=True 打开再保存——公式会被缓存值永久覆盖。
- 图表：from openpyxl.chart import BarChart, Reference；chart.add_data(Reference(ws, min_col=2, min_row=1, max_row=5), titles_from_data=True)，再 ws.add_chart(chart, "E2")。
- 合并单元格只有左上角能写；先查 ws.merged_cells.ranges。

## 4. 校验（必做）

重新 load 保存后的文件，打印关键单元格与公式，确认 sheet 数、行列数符合预期。

## 边界

- .xls（老格式）openpyxl 不支持：让用户另存 .xlsx，或用 soffice --headless --convert-to xlsx 转换。
- 超过十万行的分析可提议在同一个 venv 里装 pandas，但默认 openpyxl 够用。
- 宏（.xlsm）要 keep_vba=True 打开，否则宏丢失；不要动不认识的宏。
