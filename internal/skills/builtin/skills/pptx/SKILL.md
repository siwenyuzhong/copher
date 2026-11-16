---
description: "当需要读、写、改 PPT（.pptx）时用：提取每页文字、生成幻灯片、在原有模板上改内容加页。"
metadata:
  tools: "shell, read, write, inspect_file"
---

# PPT 处理

用 python-pptx。改已有演示文稿时先摸清它的版式（layouts）和占位符再动手——每个模板的版式顺序都不一样，背索引号必错。

## 0. 环境（office 技能共用一个 venv）

    PY=.copher/office-venv/bin/python
    [ -x "$PY" ] || python3 -m venv .copher/office-venv
    "$PY" -c "import pptx" 2>/dev/null || "$PY" -m pip install -q python-pptx \
      || "$PY" -m pip install -q python-pptx -i https://pypi.tuna.tsinghua.edu.cn/simple

venv 建在工作区 .copher/ 下，之后所有脚本都用 "$PY" 跑。脚本超过一屏时先用 write 落成 .copher/office-work/xxx.py 再执行。没有 python3 时停下告诉用户装 Python 3。

## 1. 读取 / 摸清模板

    "$PY" - <<'EOF'
    from pptx import Presentation
    p = Presentation("模板.pptx")
    print("页面尺寸:", p.slide_width, p.slide_height)
    for i, l in enumerate(p.slide_layouts):
        print(f"版式{i}: {l.name}")
    for i, s in enumerate(p.slides, 1):
        print(f"== 第{i}页 (版式: {s.slide_layout.name})")
        for sh in s.shapes:
            if sh.has_text_frame:
                print(" ", sh.text_frame.text.replace("\n", " / "))
            if sh.has_table:
                for r in sh.table.rows:
                    print("  |", " | ".join(c.text for c in r.cells))
    EOF

## 2. 创建

    "$PY" - <<'EOF'
    from pptx import Presentation
    from pptx.util import Inches, Pt
    p = Presentation()
    p.slide_width, p.slide_height = Inches(13.333), Inches(7.5)  # 16:9
    s = p.slides.add_slide(p.slide_layouts[0])
    s.shapes.title.text = "标题"
    s.placeholders[1].text = "副标题"
    s = p.slides.add_slide(p.slide_layouts[5])  # 索引按 §1 先确认，默认模板 5 是「仅标题」
    s.shapes.title.text = "要点"
    tb = s.shapes.add_textbox(Inches(0.8), Inches(1.8), Inches(11), Inches(4))
    tf = tb.text_frame
    tf.word_wrap = True
    tf.paragraphs[0].text = "第一点"
    para = tf.add_paragraph()
    para.text = "第二点"
    para.font.size = Pt(24)
    p.save("演示.pptx")
    EOF

- 中文字体：font.name 只管西文，东亚字体要写进 rPr 的 a:ea：

      from pptx.oxml.ns import qn
      rPr = run._r.get_or_add_rPr()
      ea = rPr.find(qn("a:ea"))
      if ea is None:
          ea = rPr.makeelement(qn("a:ea"), {})
          rPr.append(ea)
      ea.set("typeface", "微软雅黑")

- 图片：s.shapes.add_picture("图.png", Inches(1), Inches(2), width=Inches(5))。
- 表格：s.shapes.add_table(rows, cols, left, top, width, height).table。

## 3. 编辑已有文稿

- 替换文字保格式：遍历 shape.text_frame.paragraphs 的 runs，在 run 级改 text；整段重写会丢字体字号。
- 加页用原文稿的 slide_layouts，模板风格才一致。
- 删页/调序要动 XML：ids = list(p.slides._sldIdLst)，然后 p.slides._sldIdLst.remove(ids[i])。
- 另存新文件，用户明确说覆盖才覆盖。

## 4. 校验（必做）

重新打开数页数、提取每页首行文字确认。有 soffice 时转 PDF 逐页看：soffice --headless --convert-to pdf 演示.pptx，再用 inspect_file 检查排版（文字溢出、遮挡）。

## 边界

- .ppt 老格式不支持：soffice --headless --convert-to pptx 先转。
- 艺术字、SmartArt、动画 python-pptx 不解析，遇到时保留原样不要重建。
- 字体缺失会导致渲染替换，视觉校验时留意。
