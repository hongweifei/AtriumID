(function () {
  var messages = {
    "en-US": {
      "已复制": "Copied",
      "复制失败，请手动选择文本": "Copy failed. Select the text manually.",
      "主题：跟随系统": "Theme: system",
      "主题：浅色": "Theme: light",
      "主题：深色": "Theme: dark",
      "打开导航": "Open navigation",
      "关闭导航": "Close navigation",
      "输入 %s 以确认：": "Type %s to confirm:",
      "输入内容": "Enter value",
      "正在提交…": "Submitting…",
      "显示内容": "Show value",
      "隐藏内容": "Hide value",
      "请输入有效的 JSON。": "Enter valid JSON.",
      "上一页": "Previous page",
      "下一页": "Next page",
      "显示 %s–%s，共 %s": "Showing %s–%s of %s",
      "没有匹配的记录": "No matching records",
      "没有匹配的结果": "No matching results",
      "用户": "User",
      "OIDC 客户端": "OIDC client",
      "角色": "Role",
      "协作空间": "Collaboration space",
      "组织单元": "Organizational unit",
      "用户组": "Group",
      "表格分页": "Table pagination",
      "无法开始通行密钥登录": "Unable to start passkey sign-in",
      "通行密钥登录失败": "Passkey sign-in failed",
      "请求失败": "Request failed",
      "密码已修改，其他设备上的会话已下线。": "Password changed. Other sessions have been signed out.",
      "密钥已生成，请在验证器中添加后输入当前验证码。": "Secret generated. Add it to your authenticator, then enter the current code.",
      "动态验证码已绑定。": "Verification code set up.",
      "确认解绑动态验证码？": "Unbind the verification code?",
      "动态验证码已解绑。": "Verification code unbound.",
      "当前浏览器不支持通行密钥。": "This browser does not support passkeys.",
      "通行密钥": "Passkey",
      "通行密钥已注册。": "Passkey registered.",
      "输入当前密码以删除此通行密钥": "Enter your current password to delete this passkey",
      "通行密钥已删除。": "Passkey deleted.",
      "新的恢复码已生成，只显示这一次。": "New recovery codes generated; they are shown only once.",
      "没有登录记录": "No sign-in history",
      "正在加载…": "Loading…"
    }
  };
  var locale = document.documentElement.lang || "zh-CN";
  var catalog = messages[locale] || {};
  document.addEventListener("DOMContentLoaded", function () {
    document.querySelectorAll(".lang-switch a[href*=\"lang=\"]").forEach(function (link) {
      var target = new URL(link.getAttribute("href"), window.location.href);
      var language = target.searchParams.get("lang");
      var current = new URL(window.location.href);
      if (!language) { return; }
      current.searchParams.set("lang", language);
      link.setAttribute("href", current.toString());
    });
  });

  window.AtriumT = function (source) {
    var value = catalog[source] || source;
    for (var i = 1; i < arguments.length; i++) {
      value = value.replace(/%[sd]/, String(arguments[i]));
    }
    return value;
  };
})();
