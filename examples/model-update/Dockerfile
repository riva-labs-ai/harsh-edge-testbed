# One image for the workload (both variants), the model server and publish.py.
# The command and VARIANT are chosen in the pod spec.
FROM python:3.11-alpine
WORKDIR /app
COPY hemodel.py workload.py modelserver.py publish.py expected.py /app/
ENV PYTHONUNBUFFERED=1
CMD ["python", "/app/workload.py"]
