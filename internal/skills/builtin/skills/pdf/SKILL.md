---
description: "当需要生成、合并、拆分、旋转 PDF 或提取其中表格时用；只读内容或看扫描件直接用 inspect_file。"
metadata:
  tools: "shell, read, write, inspect_file"
---

# PDF 处理

分工先记牢：只是读一份 PDF 的文字、或看扫描件/图表长什么样，用 inspect_file——它自己抽文字层，扫描件渲染成图给能看的模型，不需要本技能。本技能管的是「动文件」：生成、合并、拆分、旋转、加解密、提取表格。

库按活选：pypdf 管页面级操作，reportlab 管从零生成，pdfplumber 管按坐标提取文字和表格。

## 0. 环境（office 技能共用一个 venv）

    PY=.copher/office-venv/bin/python
    [ -x "$PY" ] || python3 -m venv .copher/office-venv
    "$PY" -c "import pypdf, reportlab, pdfplumber" 2>/dev/null \
      || "$PY" -m pip install -q pypdf reportlab pdfplumber \
      || "$PY" -m pip install -q pypdf reportlab pdfplumber -i https://pypi.tuna.tsinghua.edu.cn/simple

venv 建在工作区 .copher/ 下，之后所有脚本都用 "$PY" 跑。脚本超过一屏时先用 write 落成 .copher/office-work/xxx.py 再执行。没有 python3 时停下告诉用户装 Python 3。

## 1. 页面级操作（pypdf）

    "$PY" - <<'EOF'
    from pypdf import PdfReader, PdfWriter
    w = PdfWriter()
    w.append("甲.pdf")          # 合并：按顺序 append 多个文件
    w.append("乙.pdf")
    w.write("合并.pdf")

    r = PdfReader("大.pdf")     # 拆分：一页一个文件
    for i, page in enumerate(r.pages):
        w = PdfWriter()
        w.add_page(page)
        w.write(f"第{i+1}页.pdf")

    r = PdfReader("斜.pdf")     # 旋转：每页顺时针 90 度
    w = PdfWriter()
    for page in r.pages:
        page.rotate(90)
        w.add_page(page)
    w.write("转正.pdf")
    EOF

加密：w.encrypt("密码") 后再 write。解密：PdfReader("密.pdf", password="密码")。页数、书签、元数据：len(r.pages)、r.outline、r.metadata。

## 2. 从零生成（reportlab）

中文用内置 CID 字体 STSong-Light，不需要字体文件：

    "$PY" - <<'EOF'
    from reportlab.lib.pagesizes import A4
    from reportlab.lib.styles import ParagraphStyle
    from reportlab.pdfbase import pdfmetrics
    from reportlab.pdfbase.cidfonts import UnicodeCIDFont
    from reportlab.platypus import SimpleDocTemplate, Paragraph, Spacer, Table, TableStyle
    from reportlab.lib import colors
    pdfmetrics.registerFont(UnicodeCIDFont("STSong-Light"))
    zh = ParagraphStyle("zh", fontName="STSong-Light", fontSize=12, leading=18)
    doc = SimpleDocTemplate("报告.pdf", pagesize=A4)
    grid = Table([["项目", "金额"], ["差旅", "1200"]])
    grid.setStyle(TableStyle([
        ("GRID", (0, 0), (-1, -1), 0.5, colors.grey),
        ("FONTNAME", (0, 0), (-1, -1), "STSong-Light"),
    ]))
    doc.build([
        Paragraph("季度报告", zh),
        Spacer(1, 12),
        Paragraph("正文第一段。", zh),
        grid,
    ])
    EOF

表格两件事缺一不可：GRID 边框（无边框 pdfplumber 默认策略认不出来，见 §3）；FONTNAME 指到 CID 字体——Table 单元格默认 Helvetica，中文会渲染成乱码，Paragraph 的字体不会继承过去。

精确坐标排版（证书、标签）用 canvas.Canvas，drawString(x, y, 文本)，单位是点（1/72 英寸），原点在左下角。

## 3. 提取表格与按坐标取文字（pdfplumber）

    "$PY" - <<'EOF'
    import pdfplumber
    with pdfplumber.open("报表.pdf") as pdf:
        print("页数:", len(pdf.pages))
        for i, page in enumerate(pdf.pages, 1):
            for t in page.extract_tables():
                print(f"== 第{i}页表格")
                for row in t:
                    print(row)
    EOF

- 表格线不全时 extract_tables 会拆碎或认不出：传 table_settings={"vertical_strategy": "text", "horizontal_strategy": "text"} 按文字对齐猜；少于三行的小表格还要加 "min_words_vertical": 1——默认要求一列至少三个词，两行的表直接认不出。
- 只要某块区域：page.crop((x0, top, x1, bottom)).extract_text()，坐标单位是点。
- 渲染某页成图：page.to_image(resolution=150).save("页1.png")，再交给 inspect_file 看。

## 4. 校验（必做）

重新用 PdfReader 打开产物：数页数、抽第一页文字（page.extract_text()）确认内容落盘。生成类任务有 soffice 或渲染图时用 inspect_file 看一眼排版。

## 边界

- 扫描件没有文字层，extract_text 返回空是正常的——交给 inspect_file 渲染后看；要可搜索的 PDF 需要 OCR（ocrmypdf），先问用户再装。
- 加密 PDF 要密码，用户给不出就停，不要尝试绕过。
- PDF 转 Word/Excel 没有无损方案；soffice --headless --convert-to docx 能转但排版会丢，转前提个醒。
- 表单填写（AcroForm）用 pypdf 的 update_page_form_field_values，填完设 NeedAppearances 让阅读器重绘。
