# TokenManager 服务迁移验收（2026-12-02）

旧机的用户级 TokenManager 与外部管理代理均已停止；主服务和代理 socket 已禁用自启。旧安装及数据保留在原账户的 `~/.local/tokenmanager`。新机从旧机已安装的程序和离线数据恢复到 `/opt/tokenmanager`，未从当前源码重建，也未部署推理模型。

| 验收项 | 实测结果 |
| --- | --- |
| 离线数据 | SQLite 完整性检查为 `ok`，WAL 无待合并内容。启动前核对程序、数据库和主密钥，两端 SHA-256 一致。 |
| 服务 | 系统级 `tokenmanager.service` 为 `active (running)`、`enabled`，由专用账户运行。未重启整机。 |
| 管理面 | 仅监听 `127.0.0.1:19090`；健康与就绪检查均为 HTTP 200，SSH 隧道实测就绪检查为 200。管理初始化状态为 `active`，没有开放旧的外部代理。 |
| 推理面 | 从旧机请求新机 OpenAI 端口 9091 和 Claude 端口 9092，合法协议请求不带 API Key 均为 HTTP 401。 |
| 推理边界 | 迁移前数据库有 1 个管理员，未配置 API Key、后端或逻辑模型；未验证模型生成。 |

以上是迁移刚完成时的状态，当时通过 SSH 转发访问管理面。当前管理入口见下节；推理客户端继续使用新机的推理端口。

如需回退，先停止新机服务，确认不会自动拉起，并保全新机当前数据库及配套主密钥；不要直接用旧快照覆盖切换后的写入。旧机原管理端口 19090 已被其他服务占用，恢复前应为 TokenManager 选择空闲回环端口，不要停止占用端口的服务。

## 迁移后的局域网管理入口

S331 上的管理页面使用 **https://192.168.50.54:9394/**。TokenManager 不占用 80/443，不接受裸 IP 入口，也不为其他服务提供跳转。应用保持回环监听，证书、局域网来源白名单和推理接口保持不变。此端口是 S331 的部署配置，不更改其他主机的安装默认值。

新设备应先通过可信渠道取得并信任专用 CA 公共证书。服务器上公共证书为 `/etc/haproxy/tokenmanager-lan/admin-lan-ca.crt`，SHA-256 指纹为 `BA:EF:B7:84:90:9D:FA:6D:80:07:BE:A0:4D:02:FE:E3:6A:4F:55:5E:11:1D:1A:56:5F:A9:DF:A7:7F:4D:35:ED`。不要分发服务器的 PEM 私钥文件。服务端证书有效期至 2027-12-02 13:43:48（北京时间）；专用 CA 签名私钥签发后已移除，到期前需换发并分发新的信任证书，或改用已有组织 CA。

HAProxy 仅在指定 IPv4 的 9394 监听 HTTPS，要求 Host 为 `192.168.50.54:9394`。按 TCP 对端接受整个 `192.168.50.0/24`，不设例外；NAT 后按转换后的源地址判断，设备准入由上游负责。代理不信任客户端提供的转发头，唯一上游为回环管理监听器。参见[代理配置](../configs/deploy/s331-admin.haproxy.cfg)和 [Secure Cookie 服务覆盖](../configs/deploy/s331-admin-cookie.conf)。独立端口可避免监听冲突，但浏览器 Cookie 不按端口隔离，应避免将不受信任的 HTTPS 服务放在同一个 IP 主机名下。

实测：专用 CA 校验通过，管理首页正常，就绪接口 200，未登录会话接口 401；80/443 无监听，客户端不能经裸 IP 连接或跳转。9394 上的不带端口 Host 返回 403；同源登录探针进入 JSON 校验，旧 443 Origin 返回 403。网段外来源的连接被拒绝，伪造转发头不能放行。两个推理接口仍拒绝无 Key 请求（401）。HAProxy 与 TokenManager 均为 active/enabled。

原 Owner 已更名为 `xulab`，保留 ID 和权限，改名事务撤销了 3 条尚未撤销的会话。随后通过官方恢复命令设置了新密码并撤销旧会话。已在 9394 的 HTTPS 管理入口实测：登录 200，会话身份为 `xulab / owner`，注销 204，注销后查询会话 401。后续改密可在服务器本机交互运行：

```bash
sudo -u tokenmanager /opt/tokenmanager/bin/tokenmanager admin reset-owner-password --config /opt/tokenmanager/config/tokenmanager.yaml --username xulab
```

仅回退此入口：`sudo systemctl disable --now haproxy.service` 关闭本次专用代理；若要恢复旧的 HTTP 隧道登录，停用本次的 `/etc/systemd/system/tokenmanager.service.d/90-lan-admin.conf` 覆盖，再执行 `sudo systemctl daemon-reload && sudo systemctl restart tokenmanager.service`。不需要更改数据库。
