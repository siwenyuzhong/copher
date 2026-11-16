// highlight.js 只给主入口带类型，`lib/languages/<x>` 这些子路径既没有 .d.ts 也没在
// exports 里声明 types 条件，于是逐个 import 语法在类型上是一片空白。这里补上那一份形状，
// 换掉 lowlight 的 all —— 后者会把一百九十种语法整个打进产物，而这里只要那二十种。
declare module "highlight.js/lib/languages/*" {
  import type { LanguageFn } from "highlight.js";
  const defineLanguage: LanguageFn;
  export default defineLanguage;
}
