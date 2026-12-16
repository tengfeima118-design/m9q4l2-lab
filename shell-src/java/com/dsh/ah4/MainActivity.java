package com.dsh.ah4;

import android.app.Activity;
import android.content.Intent;
import android.net.Uri;
import android.os.Bundle;
import android.os.Message;
import android.webkit.WebSettings;
import android.webkit.WebView;
import android.webkit.WebViewClient;
import android.webkit.WebChromeClient;

/**
 * 面板容器：加载本机 17864 网关面板。
 *
 * 首次打开 404 修复：先加载本地一个极简“启动中”页面（data URL），
 * 由该页轮询 http://127.0.0.1:17864/healthz，返回 200 后再 location.href 到面板。
 */
public class MainActivity extends Activity {
    static final String PANEL_URL = "http://127.0.0.1:17864/panel/";

    private static final String BOOT_HTML =
        "<!DOCTYPE html><html><head><meta charset=utf-8><meta name=viewport content=\"width=device-width,initial-scale=1\">" +
        "<style>body{background:#0f1115;color:#ddd;font-family:system-ui;display:flex;align-items:center;" +
        "justify-content:center;height:100vh;margin:0}pre{font-size:13px;opacity:.8}</style></head><body><pre id=st>启动网关中...</pre>" +
        "<script>var n=0;function go(){fetch('http://127.0.0.1:17864/healthz',{cache:'no-store'}).then(function(r){if(r.status){location.href='http://127.0.0.1:17864/panel/';return;}throw 0;})" +
        ".catch(function(){n++;document.getElementById('st').textContent='启动网关中... ('+n+')';setTimeout(go,500);});}go();</script></body></html>";

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        startService(new Intent(this, GatewayService.class));

        WebView wv = new WebView(this);
        setContentView(wv);
        WebSettings s = wv.getSettings();
        s.setJavaScriptEnabled(true);
        s.setDomStorageEnabled(true);
        s.setAllowFileAccess(false);
        s.setUseWideViewPort(true);
        s.setLoadWithOverviewMode(true);
        s.setSupportMultipleWindows(true);

        wv.setWebChromeClient(new WebChromeClient() {
            @Override
            public boolean onCreateWindow(WebView view, boolean isDialog, boolean isUserGesture, Message resultMsg) {
                WebView popup = new WebView(MainActivity.this);
                popup.setWebViewClient(new WebViewClient() {
                    @Override
                    public boolean shouldOverrideUrlLoading(WebView v, String url) {
                        if (url != null) {
                            try { startActivity(new Intent(Intent.ACTION_VIEW, Uri.parse(url))); } catch (Throwable ignored) {}
                        }
                        return true;
                    }
                });
                WebView.WebViewTransport t = (WebView.WebViewTransport) resultMsg.obj;
                t.setWebView(popup);
                resultMsg.sendToTarget();
                return true;
            }
        });
        wv.setWebViewClient(new WebViewClient() {
            @Override
            public boolean shouldOverrideUrlLoading(WebView v, String url) {
                if (url == null) return false;
                if (url.startsWith("http://127.0.0.1:17864/") || url.startsWith("about:blank") || url.startsWith("data:")) return false;
                try { startActivity(new Intent(Intent.ACTION_VIEW, Uri.parse(url))); } catch (Throwable ignored) {}
                return true;
            }
        });
        wv.loadDataWithBaseURL(null, BOOT_HTML, "text/html", "utf-8", null);
    }

    @Override
    public void onBackPressed() { finish(); }
}
