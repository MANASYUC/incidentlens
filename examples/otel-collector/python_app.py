"""A non-Go app that reports to IncidentLens through the Collector.

Simulates two Python services, "py-shop" and "py-stock", with the official
OpenTelemetry SDK over OTLP/gRPC. py-shop calls py-stock by IP address only
(no peer.service), and one in four calls fails with a 503 and an error log.

    pip install "opentelemetry-sdk>=1.46" "opentelemetry-exporter-otlp-proto-grpc>=1.46"
    python examples/otel-collector/python_app.py --endpoint localhost:14317 --requests 40
"""

import argparse
import random
import time

from opentelemetry.exporter.otlp.proto.grpc.log_exporter import OTLPLogExporter
from opentelemetry.exporter.otlp.proto.grpc.trace_exporter import OTLPSpanExporter
from opentelemetry.logs import SeverityNumber
from opentelemetry.sdk.logs import LoggerProvider
from opentelemetry.sdk.logs.export import BatchLogRecordProcessor
from opentelemetry.sdk.resources import Resource
from opentelemetry.sdk.trace import TracerProvider
from opentelemetry.sdk.trace.export import BatchSpanProcessor
from opentelemetry.trace import SpanKind, Status, StatusCode


def service(name, endpoint):
    res = Resource.create({"service.name": name, "service.version": "1.0.0"})
    tp = TracerProvider(resource=res)
    tp.add_span_processor(BatchSpanProcessor(OTLPSpanExporter(endpoint=endpoint, insecure=True)))
    lp = LoggerProvider(resource=res)
    lp.add_log_record_processor(BatchLogRecordProcessor(OTLPLogExporter(endpoint=endpoint, insecure=True)))
    logger = lp.get_logger(name)

    def log(level, message, **attrs):
        # Emitted inside the active span, so it carries its trace and span IDs.
        sev = SeverityNumber.ERROR if level == "error" else SeverityNumber.INFO
        logger.emit(severity_number=sev, severity_text=level.upper(), body=message, attributes=attrs)

    return tp, lp, tp.get_tracer(name), log


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--endpoint", default="localhost:14317")
    ap.add_argument("--requests", type=int, default=40)
    args = ap.parse_args()

    shop_tp, shop_lp, shop, shop_log = service("py-shop", args.endpoint)
    stock_tp, stock_lp, stock, stock_log = service("py-stock", args.endpoint)

    for i in range(args.requests):
        fail = i % 4 == 3
        with shop.start_as_current_span("GET /buy", kind=SpanKind.SERVER,
                                        attributes={"http.request.method": "GET", "http.route": "/buy"}) as root:
            with shop.start_as_current_span("GET", kind=SpanKind.CLIENT,
                                            attributes={"server.address": "10.0.9.4", "server.port": 8000}) as call:
                # py-stock's server span is a child of py-shop's client span,
                # as context propagation would make it across a real network hop.
                with stock.start_as_current_span("GET /stock", kind=SpanKind.SERVER) as srv:
                    time.sleep(random.uniform(0.005, 0.02))
                    code = 503 if fail else 200
                    srv.set_attribute("http.response.status_code", code)
                    if fail:
                        srv.set_status(Status(StatusCode.ERROR, "stock database unavailable"))
                        stock_log("error", "stock lookup failed: database unavailable", sku=f"sku-{i}")
                    else:
                        stock_log("info", "stock checked", sku=f"sku-{i}")
                call.set_attribute("http.response.status_code", code)
                if fail:
                    call.set_status(Status(StatusCode.ERROR))
            root.set_attribute("http.response.status_code", 502 if fail else 200)
            if fail:
                root.set_status(Status(StatusCode.ERROR))
                shop_log("error", "purchase failed: stock service returned 503")
        time.sleep(0.05)

    for p in (shop_tp, stock_tp, shop_lp, stock_lp):
        p.shutdown()
    print(f"sent {args.requests} traces ({args.requests // 4} failing) to {args.endpoint}")


if __name__ == "__main__":
    main()
