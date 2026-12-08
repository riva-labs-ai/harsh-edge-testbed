# One image for the agent (both variants) and the far-side stub endpoint.
FROM python:3.11-alpine
WORKDIR /app
COPY agent.py endpoint.py /app/
ENV PYTHONUNBUFFERED=1
CMD ["python", "/app/agent.py"]
