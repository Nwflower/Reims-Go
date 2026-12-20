# OpenCore 资源包插件

`opencore.assets` 是一个 L3 独立进程插件，为 `reims-util` 准备它在构建 macOS 虚拟机 OpenCore 镜像时从 GitHub 下载的两个固定资源包：

| 文件 | 来源 | SHA-256 |
| :--- | :--- | :--- |
| `OpenCore-1.0.8-RELEASE.zip` | `acidanthera/OpenCorePkg` 1.0.8 Release | `2011e8b7…b6d27b` |
| `OcBinaryData-32500d5e….zip` | `acidanthera/OcBinaryData` 提交 `32500d5e` 的归档 | `1ced15b4…623741` |

插件把通过校验的文件放到 `<数据目录>/cache/reims-util/`，即 `reims-util` 读取缓存的位置；任一文件缺失或不匹配时它按固定摘要重新下载或要求重新导入。

## 构建

在仓库根目录执行。`bin/opencore-assets.exe` 随插件包一起分发：

```powershell
go build -trimpath -ldflags "-s -w" -o plugins/opencore-assets/bin/opencore-assets.exe ./plugins/opencore-assets/sidecar
```

## 打包与导入

```powershell
reims-go plugin pack --out opencore.assets-1.0.3.zip plugins/opencore-assets
reims-go plugin install opencore.assets-1.0.3.zip
```

插件默认未启用；在「插件」页启用后，全局设置页会出现「OpenCore 资源包」入口，可查看两个资源包的就绪状态、下载（直连失败时经镜像站重试）或导入本地包。

视图入口声明为 `entry.panelDir: "view"` + 视图 `entry: "index.html"`，即页面在 `view/index.html`。包根的 `index.html` 只是一个 `<meta refresh>` 跳转页：宿主若按「`entry` 相对包根」取页面会先打开它再跳到 `view/index.html`，按「`entry` 相对 `panelDir`」取的宿主则直接命中 `view/index.html`，两种实现都能显示。

## 权限与边界

- 声明权限仅 `ui:slot`（提供视图与命令入口），不读取虚拟机、不请求提权、不落盘到插件目录之外的其他位置。
- 所有下载与导入都必须匹配上表摘要才会写入缓存，校验失败不会留下临时文件。
- 插件停用后不再出现在设置页，缓存文件保留给 `reims-util` 复用。
- 它与内置的「OpenCore 资源准备」插件共用同一组摘要；两者同时存在时，谁先补齐缓存都不会影响最终创建。
