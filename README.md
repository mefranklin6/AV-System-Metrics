# AV-System-Metrics

A standardized collection of systems to gather metric and usage data from commercial AV control systems and related devices.

This system replaces and expands upon my previous project: [Extron Database Connector](https://github.com/mefranklin6/ExtronDatabaseConnector)

## Reason

This system is for you if you've ever been asked:

- "How often is the camera actually used in this room?",
- "Can we get rid of this input device?",
- "When was the system last turned off?",
- "Has anyone ever pressed this button?"

Granular usage and metric data from your AV control systems and related devices, providing insights into how the systems are actually being used and helping inform decisions about system management, optimization and UX design.

## Overview

![main overview](/images/main_overview.png)

Control processors send data to a server (or serverless cloud function) which inserts metric data into a database.

## Setup

1. Choose a hosting option below. Follow the readme file in the corresponding folder for detailed setup instructions.
2. Incorporate the appropriate client code/driver/module into your existing control system. See the Supported Clients section below and follow the readme documents.

## Hosting Options

There are currently two hosting systems that will support any AV controller or device that can send REST requests, which should be almost all commercial AV control systems.

- [Serverless cloud-native implementation in AWS using Lambda and DynamoDB](/AWS_Serverless/README.md)

- [Self-Hosted Docker Compose system using Go and PostgreSQL](/Self_Hosted/README.md)

- [Deprecated self-hosted adapter for the archived Extron REST connector](/Self_Hosted_OLD/README.md)

The client modules and the GCP driver send [ingest contract v2](/Ingest_Contract_v2.md), which the self-hosted system accepts. The AWS implementation accepts contract v1 for now; use the v1 client modules at the [`clients-v1-final`](https://github.com/mefranklin6/AV-System-Metrics/tree/clients-v1-final/Clients) tag with it.

## Supported Clients

### Fully tested and validated

- [Extron Control Script Python](/Clients/Extron%20ECS/README.md) (the contract v2 module is tested on a workstation against the server; processor testing is in progress)
- [Generic Python 3](/Clients/Extron%20ECS/README.md) (simply run the ECS module on a workstation)

### In testing

- [Extron Global Configurator Plus driver](/Clients/Extron%20GCP/README.md)

### AI-written and not yet tested (Testers Needed!)

- [Crestron C#](/Clients/Crestron_AI_Generated/README.md)
- [AMX MUSE Python](/Clients/AMX_AI_Generated/README.md) (Pure Python implementation tested working on a workstation)
- [QSC Q-SYS Lua](/Clients/QSC_AI_Generated/README.md)

### Build your own

Don't see your system here? Consider making one with the included [Developer Guide](/Clients/Developer%20Guide/README.md).

### What to report

The [Implementation Guide](/Implementation_Guide.md) describes what to report and how to name it, on any control platform, so data is comparable across rooms and the Metrics Visualizer can analyze it.

Tried one of the AI-written clients? Please provide feedback on your experience, any issues encountered, and any improvements that could be made. This will help in validating and refining these clients for broader use.

## Result

After initial setup and deployment, you will end up with a database containing usage and metric data as such: ![database_schema](/images/db_schema.png)

You can then analyze the data with scripts or visualize it in tools like PowerBI. The self-hosted PostgreSQL deployment can also publish a database port for pgAdmin or similar tools when explicitly enabled in its `.env` file. ![power_bi_example](/images/power_bi_example.png)

## Live Monitoring (Optional)

The [Monitoring Dashboard](/monitoring_dashboard_app/monitoring_dashboard_app/README.md) gives your help desk a live view of every room: which rooms stopped reporting, which devices are disconnected, and which keep changing state, within seconds of it happening. It states facts only, such as "Projector 1 in SCI-101 changed between Connected and Disconnected 6 times in the last 30 minutes".

The self-hosted [API server](/Self_Hosted/api/README.md) hosts it, so people open it in a browser on a computer or phone and sign in with an account you create. It targets WCAG 2.2 AA accessibility.

## Reporting and Visualization (Optional)

Two optional add-ons help you get answers out of the data. Both are read-only: they never change the metrics database, and they are separate from data collection, so turning them on or off does not change how your control processors send metrics.

- [API server](/Self_Hosted/api/README.md) - a read-only REST API for the self-hosted system, off by default, with its own token and its own read-only database account. Use it to build your own reports and apps.
- [Metrics Visualizer](/visualizer_app/metrics_visualizer/README.md) - an accessible desktop and web app that shows how rooms and devices are actually used, such as which inputs people pick and which rooms go offline. It reads from the API server or from an export file, including data sent before contract v2. The API server also hosts its web version, where people sign in with the same accounts as the Monitoring Dashboard.

## Contributions encouraged

The goal of this project is to provide a solution for every major AV control system, with a variety of hosting options. I only have access to a limited number of proprietary control systems and only have experience with a limited number of cloud providers, so contributions are highly encouraged!
