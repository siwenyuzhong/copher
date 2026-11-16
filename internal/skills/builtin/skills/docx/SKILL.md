---
description: "当需要读、写、改 Word（.docx）时用：提取正文与表格、生成文档、在原文件上编辑并保留样式。"
metadata:
  tools: "shell, read, write, inspect_file"
---

# Word 文档处理

用 python-docx 操作 .docx，脚本经 shell 跑。改已有文档一律在原文件对象上改后另存，不要读出来重建——重建会丢样式、页眉页脚、批注和修订。

## 0. 环境（office 技能共用一个 venv）

    PY=.copher/office-venv/bin/python
    [ -x "$PY" ] || python3 -m venv .copher/office-venv
    "$PY" -c "import docx" 2>/dev/null || "$PY" -m pip install -q python-docx \
      || "$PY" -m pip install -q python-docx -i https://pypi.tuna.tsinghua.edu.cn/simple

venv 建在工作区 .copher/ 下，之后所有脚本都用 "$PY" 跑。脚本超过一屏时先用 write 落成 .copher/office-work/xxx.py 再执行，便于改了重跑。机器上没有 python3 时停下告诉用户装 Python 3，不要换方案硬猜文件内容。

## 1. 读取

按文档顺序提取段落和表格（只遍历 paragraphs 会漏掉表格）：

    "$PY" - <<'EOF'
    from docx import Document
    from docx.table import Table
    from docx.text.paragraph import Paragraph
    d = Document("报告.docx")
    for el in d.element.body:
        if el.tag.endswith('}p'):
            p = Paragraph(el, d)
            if p.text.strip():
                print(f"[{p.style.name}] {p.text}")
        elif el.tag.endswith('}tbl'):
            for row in Table(el, d).rows:
                print(" | ".join(c.text for c in row.cells))
    EOF

长文档先打印结构（标题层级、段落数、表格数），再按需取局部，不要把整篇灌进上下文。

## 2. 创建

    "$PY" - <<'EOF'
    from docx import Document
    from docx.shared import Cm
    d = Document()
    d.add_heading("季度报告", 0)
    d.add_heading("一、概述", 1)
    p = d.add_paragraph("正文 ")
    p.add_run("加粗部分").bold = True
    t = d.add_table(rows=1, cols=3)
    t.style = "Table Grid"
    for i, h in enumerate(["项目", "数值", "备注"]):
        t.rows[0].cells[i].text = h
    d.save("报告.docx")
    EOF

- 中文字体要设两处：font.name 只管西文，东亚字体在 rPr 上。先设 font.name（这会创建 rPr），再设 eastAsia：

      from docx.oxml.ns import qn
      r = p.add_run("中文正文")
      r.font.name = "Times New Roman"
      r._element.rPr.rFonts.set(qn("w:eastAsia"), "宋体")

- 页边距/纸张：d.sections[0] 的 page_width / page_height / margins。
- 图片：d.add_picture("图.png", width=Cm(12))。

## 3. 编辑已有文档

- 定位段落：按文本匹配遍历 d.paragraphs；表格内的段落要另遍历 d.tables。
- 替换文本的坑：一句话常被拆成多个 run，逐 run replace 会漏。整段替换时保留首个 run 的格式：新文本写进第一个 run，其余 run 清空（p.runs[0].text = 新文本；其余 r.text = ""）。
- 追加用 d.add_paragraph / d.add_table；在指定段落前插入用 p.insert_paragraph_before()。
- 改完 d.save("报告-改.docx") 另存；用户明确说覆盖原文件才覆盖。

## 4. 校验（必做）

重新打开保存后的文件，打印段落数、表格数和关键文本，确认改动落盘且文档能正常解析。机器上有 soffice（LibreOffice）时可转 PDF 做视觉检查：soffice --headless --convert-to pdf 报告-改.docx，再用 inspect_file 看渲染结果。

## 边界

- .doc（97-2003 二进制）python-docx 读不了：macOS 用 textutil -convert docx 文件.doc 先转换，或让用户另存为 .docx。
- 批注、修订、域代码不要手改 XML 去动；需要保留它们时只做段落级文本操作。
- 加密/受保护文档打不开时直说，不要尝试绕过。
